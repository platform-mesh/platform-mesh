/*
Copyright The Platform Mesh Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package migrations

import (
	"context"
	"fmt"
	"slices"
	"strings"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// fgaAccountType is the OpenFGA type of an account.
const fgaAccountType = "core_platform-mesh_io_account"

var assignableRoles = []string{pmauthorization.Owner, pmauthorization.Member}

// importRoles copies the role assignments of the account workspace at path
// from OpenFGA, where earlier releases kept them, to role bindings.
//
// It runs before the workspace binds the authorization export, and only then.
// The authorization-controller reaches a workspace through that binding and
// removes every assignment from OpenFGA that has no role binding, so the copy
// has to come first. Once bound, the role bindings are what counts: a copy
// would bring back a role that was just revoked.
func importRoles(ctx context.Context, deps Deps, path string, workspace ctrlruntimeclient.Client) error {
	var info pmcorev1alpha1.AccountInfo
	if err := workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil // Not the workspace of an account.
		}
		return fmt.Errorf("getting AccountInfo: %w", err)
	}
	account := info.Spec.Account
	if account.Name == "" || account.OriginClusterId == "" || account.GeneratedClusterId == "" {
		return fmt.Errorf("AccountInfo does not name the account yet")
	}

	storeID, err := organizationStoreID(ctx, deps, path)
	if err != nil {
		return err
	}
	// Earlier releases did not record the store, the authorization-controller needs it.
	if info.Spec.FGA.Store.Id != storeID {
		before := info.DeepCopy()
		info.Spec.FGA.Store.Id = storeID
		if err := workspace.Patch(ctx, &info, ctrlruntimeclient.MergeFrom(before)); err != nil {
			return fmt.Errorf("recording the OpenFGA store in AccountInfo: %w", err)
		}
	}

	importer := roleImporter{fga: deps.OpenFGA, store: storeID, workspace: workspace, path: path}
	if err := importer.importAccount(ctx, account); err != nil {
		return err
	}
	var namespaces corev1.NamespaceList
	if err := workspace.List(ctx, &namespaces); err != nil {
		return fmt.Errorf("listing namespaces: %w", err)
	}
	// OpenFGA keeps the assignments of deleted namespaces. Starting from the
	// namespaces that exist leaves those behind.
	for i := range namespaces.Items {
		if namespaces.Items[i].DeletionTimestamp.IsZero() {
			if err := importer.importNamespace(ctx, account.GeneratedClusterId, namespaces.Items[i].Name); err != nil {
				return err
			}
		}
	}

	// A creator who still is an owner has a role binding now. Without the
	// mark the account-operator would make a removed one owner again.
	return markCreatorPublished(ctx, deps, path, account.Name)
}

func organizationStoreID(ctx context.Context, deps Deps, path string) (string, error) {
	name, _, _ := strings.Cut(strings.TrimPrefix(path, orgsPath+":"), ":")
	orgs, err := deps.KcpHelper.NewKcpClient(deps.Config, orgsPath)
	if err != nil {
		return "", err
	}
	var store pmopenfgav1alpha1.Store
	if err := orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &store); err != nil {
		return "", fmt.Errorf("getting the OpenFGA store of organization %s: %w", name, err)
	}
	if store.Status.StoreID == "" {
		return "", fmt.Errorf("the OpenFGA store of organization %s is not ready", name)
	}
	return store.Status.StoreID, nil
}

func markCreatorPublished(ctx context.Context, deps Deps, path, name string) error {
	parent, err := deps.KcpHelper.NewKcpClient(deps.Config, path[:strings.LastIndex(path, ":")])
	if err != nil {
		return err
	}
	var account pmcorev1alpha1.Account
	if err := parent.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &account); err != nil {
		return fmt.Errorf("getting Account %s: %w", name, err)
	}
	if account.Annotations[pmauthorization.CreatorPublishedAnnotation] == "true" {
		return nil
	}
	before := account.DeepCopy()
	if account.Annotations == nil {
		account.Annotations = map[string]string{}
	}
	account.Annotations[pmauthorization.CreatorPublishedAnnotation] = "true"
	if err := parent.Patch(ctx, &account, ctrlruntimeclient.MergeFrom(before)); err != nil {
		return fmt.Errorf("marking the creator of Account %s: %w", name, err)
	}
	return nil
}

type roleImporter struct {
	fga       fga.OpenFGAServiceClient
	store     string
	workspace ctrlruntimeclient.Client
	path      string
}

func (i roleImporter) importAccount(ctx context.Context, account pmcorev1alpha1.AccountLocation) error {
	var current rbacv1.ClusterRoleBindingList
	if err := i.workspace.List(ctx, &current, ctrlruntimeclient.MatchingLabels{pmauthorization.ManagedLabel: "true"}); err != nil {
		return fmt.Errorf("listing ClusterRoleBindings: %w", err)
	}
	id := account.OriginClusterId + "/" + account.Name
	for _, role := range assignableRoles {
		users, err := i.assignees(ctx, "role:"+fgaAccountType+"/"+id+"/"+role, role, fgaAccountType+":"+id)
		if err != nil {
			return err
		}
		for _, user := range users {
			assigned := slices.ContainsFunc(current.Items, func(binding rbacv1.ClusterRoleBinding) bool {
				got, ok := pmauthorization.RoleOf(&binding)
				return ok && got == role && hasUser(binding.Subjects, user)
			})
			if assigned {
				continue
			}
			if err := i.create(ctx, pmauthorization.NewBinding(pmauthorization.RoleAssignmentBindingName(role, user), role, user)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i roleImporter) importNamespace(ctx context.Context, cluster, namespace string) error {
	var current *rbacv1.RoleBindingList
	id := cluster + "/" + namespace
	for _, role := range assignableRoles {
		users, err := i.assignees(ctx, "role:core_namespace/"+id+"/"+role, role, "core_namespace:"+id)
		if err != nil {
			return err
		}
		for _, user := range users {
			if current == nil {
				current = &rbacv1.RoleBindingList{}
				if err := i.workspace.List(ctx, current, ctrlruntimeclient.InNamespace(namespace), ctrlruntimeclient.MatchingLabels{pmauthorization.ManagedLabel: "true"}); err != nil {
					return fmt.Errorf("listing RoleBindings in namespace %s: %w", namespace, err)
				}
			}
			assigned := slices.ContainsFunc(current.Items, func(binding rbacv1.RoleBinding) bool {
				got, ok := pmauthorization.NamespaceRoleOf(&binding)
				return ok && got == role && hasUser(binding.Subjects, user)
			})
			if assigned {
				continue
			}
			err := i.create(ctx, pmauthorization.NewNamespaceBinding(namespace, pmauthorization.RoleAssignmentBindingName(role, user), role, user))
			if apierrors.IsNotFound(err) || apierrors.HasStatusCause(err, corev1.NamespaceTerminatingCause) {
				return nil // Deleted since it was listed.
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (i roleImporter) create(ctx context.Context, binding ctrlruntimeclient.Object) error {
	if err := i.workspace.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating role binding %s: %w", ctrlruntimeclient.ObjectKeyFromObject(binding), err)
	}
	return nil
}

func hasUser(subjects []rbacv1.Subject, user string) bool {
	return slices.Contains(subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user})
}

// assignees returns the users assigned to roleObject, none when the role is
// not linked to object: those users have no access through it.
func (i roleImporter) assignees(ctx context.Context, roleObject, role, object string) ([]string, error) {
	tuples, err := i.read(ctx, &fga.ReadRequestTupleKey{Object: roleObject, Relation: "assignee"})
	if err != nil || len(tuples) == 0 {
		return nil, err
	}
	links, err := i.read(ctx, &fga.ReadRequestTupleKey{User: roleObject + "#assignee", Relation: role, Object: object})
	if err != nil || len(links) == 0 {
		return nil, err
	}
	var users []string
	for _, tuple := range tuples {
		user, isUser := strings.CutPrefix(tuple.GetUser(), "user:")
		if _, err := pmauthorization.OpenFGAUser(user); !isUser || err != nil || tuple.GetCondition() != nil {
			logger.LoadLoggerFromContext(ctx).Warn().Str("workspace", i.path).Str("role", roleObject).Str("assignee", tuple.GetUser()).
				Msg("Skipped a role assignment that cannot be expressed as a role binding of a user")
			continue
		}
		users = append(users, user)
	}
	return users, nil
}

func (i roleImporter) read(ctx context.Context, key *fga.ReadRequestTupleKey) ([]*fga.TupleKey, error) {
	var tuples []*fga.TupleKey
	req := &fga.ReadRequest{StoreId: i.store, TupleKey: key, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY}
	for {
		response, err := i.fga.Read(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("reading role assignments of %s from OpenFGA: %w", key.GetObject(), err)
		}
		for _, tuple := range response.GetTuples() {
			tuples = append(tuples, tuple.GetKey())
		}
		req.ContinuationToken = response.GetContinuationToken()
		if req.ContinuationToken == "" {
			return tuples, nil
		}
	}
}

// releaseCreatorTuples takes the creator of the organization at path out of its
// Store. Earlier releases kept that assignment there, and the
// pm-openfga-operator would write it again after the role is revoked. It is
// checked on every run: an old pm-openfga-operator puts it back while the
// upgrade rolls out.
func releaseCreatorTuples(ctx context.Context, deps Deps, path string, workspace ctrlruntimeclient.Client) error {
	orgs, err := deps.KcpHelper.NewKcpClient(deps.Config, orgsPath)
	if err != nil {
		return err
	}
	var store pmopenfgav1alpha1.Store
	if err := orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: strings.TrimPrefix(path, orgsPath+":")}, &store); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	if !store.DeletionTimestamp.IsZero() {
		return nil
	}
	var info pmcorev1alpha1.AccountInfo
	if err := workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	id := info.Spec.Account.OriginClusterId + "/" + info.Spec.Account.Name
	roleObject := "role:" + fgaAccountType + "/" + id + "/" + pmauthorization.Owner
	owned := func(tuple pmopenfgav1alpha1.Tuple) bool {
		return (tuple.Object == roleObject && tuple.Relation == "assignee") ||
			(tuple.Object == fgaAccountType+":"+id && tuple.Relation == pmauthorization.Owner && tuple.User == roleObject+"#assignee")
	}
	if !slices.ContainsFunc(store.Spec.Tuples, owned) {
		return nil
	}
	// The status first: a tuple that is in the status and no longer in the
	// spec gets deleted from OpenFGA. The lock makes the spec patch fail when
	// the pm-openfga-operator wrote the status in between.
	before := store.DeepCopy()
	store.Status.ManagedTuples = slices.DeleteFunc(store.Status.ManagedTuples, owned)
	if len(store.Status.ManagedTuples) != len(before.Status.ManagedTuples) {
		if err := orgs.Status().Patch(ctx, &store, ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("releasing the creator from the status of Store %s: %w", store.Name, err)
		}
	}
	before = store.DeepCopy()
	store.Spec.Tuples = slices.DeleteFunc(store.Spec.Tuples, owned)
	if err := orgs.Patch(ctx, &store, ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})); err != nil {
		return fmt.Errorf("releasing the creator from Store %s: %w", store.Name, err)
	}
	return nil
}
