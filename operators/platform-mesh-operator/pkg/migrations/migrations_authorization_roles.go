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

	parent, err := deps.KcpHelper.NewKcpClient(deps.Config, path[:strings.LastIndex(path, ":")])
	if err != nil {
		return err
	}
	var object pmcorev1alpha1.Account
	if err := parent.Get(ctx, ctrlruntimeclient.ObjectKey{Name: account.Name}, &object); err != nil {
		return fmt.Errorf("getting Account %s: %w", account.Name, err)
	}

	importer := roleImporter{fga: deps.OpenFGA, store: storeID, workspace: workspace, path: path}
	if object.Spec.Creator != nil {
		// Earlier releases wrote the creator with dots in place of colons.
		importer.creator = strings.ReplaceAll(*object.Spec.Creator, ":", ".")
	}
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
	return markCreatorPublished(ctx, parent, &object)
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

func markCreatorPublished(ctx context.Context, parent ctrlruntimeclient.Client, account *pmcorev1alpha1.Account) error {
	if account.Annotations[pmauthorization.CreatorPublishedAnnotation] == "true" {
		return nil
	}
	before := account.DeepCopy()
	if account.Annotations == nil {
		account.Annotations = map[string]string{}
	}
	account.Annotations[pmauthorization.CreatorPublishedAnnotation] = "true"
	if err := parent.Patch(ctx, account, ctrlruntimeclient.MergeFrom(before)); err != nil {
		return fmt.Errorf("marking the creator of Account %s: %w", account.Name, err)
	}
	return nil
}

type roleImporter struct {
	fga       fga.OpenFGAServiceClient
	store     string
	workspace ctrlruntimeclient.Client
	path      string
	// creator is the creator of the account, as OpenFGA names the user.
	creator string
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
		if role == pmauthorization.Owner && slices.Contains(users, i.creator) {
			if users, err = i.withoutRevokedCreator(ctx, users, id); err != nil {
				return err
			}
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

// withoutRevokedCreator returns the owners of the account without its creator,
// when that role was revoked and is only there because the pm-openfga-operator
// of an earlier release wrote it again, which it did on every reconcile.
//
// OpenFGA cannot tell this from a creator who was made owner again on purpose.
// Those lose the role too: keeping it would give access back to someone it was
// taken from. The owners of the parent own the account as well and can assign
// it again. An organization has no such parent, so its last owner stays.
func (i roleImporter) withoutRevokedCreator(ctx context.Context, owners []string, id string) ([]string, error) {
	revoked, err := i.creatorRevoked(ctx, id)
	if err != nil || !revoked {
		return owners, err
	}
	log := logger.LoadLoggerFromContext(ctx).Warn().Str("workspace", i.path).Str("creator", i.creator)
	others := slices.DeleteFunc(slices.Clone(owners), func(user string) bool { return user == i.creator })
	if len(others) == 0 && isOrganization(i.path) {
		log.Msg("Kept the owner role of the organization's creator although it was revoked before: there is no other owner")
		return owners, nil
	}
	log.Msg("Skipped the owner role of the account's creator: it was revoked, and an earlier release assigned it again")
	return others, nil
}

// creatorRevoked reports whether the owner role was taken from the creator
// since the account exists. The role is linked to the account when that is
// created, in the same write as the creator, and the link stays until the
// account is deleted. So a creator who is newer than the link was written
// again, and the changes since the link say whether that was after a removal.
// Removals before it belong to a deleted account of the same name.
func (i roleImporter) creatorRevoked(ctx context.Context, id string) (bool, error) {
	roleObject := "role:" + fgaAccountType + "/" + id + "/" + pmauthorization.Owner
	user := "user:" + i.creator
	links, err := i.read(ctx, &fga.ReadRequestTupleKey{User: roleObject + "#assignee", Relation: pmauthorization.Owner, Object: fgaAccountType + ":" + id})
	if err != nil || len(links) == 0 {
		return false, err
	}
	assigned, err := i.read(ctx, &fga.ReadRequestTupleKey{User: user, Relation: "assignee", Object: roleObject})
	if err != nil || len(assigned) == 0 {
		return false, err
	}
	linked := links[0].GetTimestamp()
	if !assigned[0].GetTimestamp().AsTime().After(linked.AsTime()) {
		return false, nil
	}
	req := &fga.ReadChangesRequest{StoreId: i.store, Type: "role", StartTime: linked}
	for {
		response, err := i.fga.ReadChanges(ctx, req)
		if err != nil {
			return false, fmt.Errorf("reading the changes of %s from OpenFGA: %w", roleObject, err)
		}
		for _, change := range response.GetChanges() {
			key := change.GetTupleKey()
			if change.GetOperation() == fga.TupleOperation_TUPLE_OPERATION_DELETE &&
				key.GetObject() == roleObject && key.GetRelation() == "assignee" && key.GetUser() == user {
				return true, nil
			}
		}
		// The last page still has a token, for the changes to come.
		if len(response.GetChanges()) == 0 || response.GetContinuationToken() == "" {
			return false, nil
		}
		req.ContinuationToken = response.GetContinuationToken()
	}
}

// isOrganization reports whether path is the workspace of an organization.
func isOrganization(path string) bool {
	name, ok := strings.CutPrefix(path, orgsPath+":")
	return ok && !strings.Contains(name, ":")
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
	for _, assignment := range tuples {
		tuple := assignment.GetKey()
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

func (i roleImporter) read(ctx context.Context, key *fga.ReadRequestTupleKey) ([]*fga.Tuple, error) {
	var tuples []*fga.Tuple
	req := &fga.ReadRequest{StoreId: i.store, TupleKey: key, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY}
	for {
		response, err := i.fga.Read(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("reading role assignments of %s from OpenFGA: %w", key.GetObject(), err)
		}
		tuples = append(tuples, response.GetTuples()...)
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
