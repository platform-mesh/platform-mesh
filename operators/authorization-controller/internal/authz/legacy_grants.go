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

package authz

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

type legacyGrant struct {
	namespace string
	role      string
	user      string
}

// ImportLegacyGrants copies the grants for an explicit workspace inventory.
// The caller supplies the inventory after quiescing the legacy writers.
func ImportLegacyGrants(ctx context.Context, client fga.OpenFGAServiceClient, objectType string, workspaces Workspaces, inventory []pmauthorization.LegacyWorkspace) error {
	if objectType == "" {
		objectType = DefaultObjectType
	}
	backend := &openFGA{client: client, objectType: objectType}
	for _, workspace := range inventory {
		err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
			err := backend.importWorkspace(ctx, workspaces, workspace)
			if errors.Is(err, multicluster.ErrClusterNotFound) || errors.Is(err, errStorePending) {
				return false, nil
			}
			return err == nil, err
		})
		if err != nil {
			return fmt.Errorf("importing legacy grants for workspace %s: %w", workspace.Cluster, err)
		}
	}
	return nil
}

func (b *openFGA) importWorkspace(ctx context.Context, workspaces Workspaces, workspace pmauthorization.LegacyWorkspace) error {
	core, err := workspaces.Core(workspace.Cluster)
	if err != nil {
		return err
	}
	authorization, err := workspaces.Authorization(workspace.Cluster)
	if err != nil {
		return err
	}
	var info pmcorev1alpha1.AccountInfo
	if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		return err
	}
	if !info.DeletionTimestamp.IsZero() || info.Spec.Account.GeneratedClusterId != workspace.Cluster ||
		info.Spec.Account.OriginClusterId != workspace.Origin || info.Spec.Account.Name != workspace.Name {
		return fmt.Errorf("AccountInfo does not identify the account in the legacy inventory")
	}
	if info.Spec.FGA.Store.Id != workspace.StoreID {
		return fmt.Errorf("AccountInfo refers to a different store than the legacy inventory")
	}
	return b.importLegacyGrants(ctx, &info, authorization)
}

// importLegacyGrants copies the effective direct assignments for this workspace
// from a store whose legacy grant writers have been stopped. It verifies all
// copyable grants before writing bindings and leaves the source tuples intact.
func (b *openFGA) importLegacyGrants(ctx context.Context, info *pmcorev1alpha1.AccountInfo, target ctrlruntimeclient.Client) error {
	account, err := accountFromInfo(info)
	if err != nil {
		return err
	}
	cluster := info.Spec.Account.GeneratedClusterId
	if cluster == "" {
		return fmt.Errorf("AccountInfo does not identify the workspace for legacy grants")
	}
	grants, err := b.legacyGrants(ctx, account, cluster)
	if err != nil {
		return err
	}
	for _, grant := range grants {
		if err := grant.ensureBinding(ctx, target); err != nil {
			return err
		}
	}
	return nil
}

func (b *openFGA) legacyGrants(ctx context.Context, account fgaAccount, cluster string) ([]legacyGrant, error) {
	type legacyRole struct {
		namespace   string
		role        string
		conditional bool
	}
	accountRoles := make(map[string]*fga.TupleKey, 2)
	for _, role := range []string{owner, member} {
		assignment, link := b.tuples(account, "", role)
		accountRoles[assignment.Object] = link
	}
	links := make(map[string]legacyRole)
	var unsupportedAccountLink string
	prefix := "role:core_namespace/" + cluster + "/"
	if err := b.forEachTuple(ctx, account.StoreID, nil, func(tuple *fga.TupleKey) {
		roleObject, ok := strings.CutSuffix(tuple.GetUser(), "#assignee")
		if !ok {
			return
		}
		if link := accountRoles[roleObject]; link != nil && link.GetRelation() == tuple.GetRelation() && link.GetObject() == tuple.GetObject() {
			links[roleObject] = legacyRole{role: link.GetRelation(), conditional: tuple.GetCondition() != nil}
			return
		}
		// A direct account role for the same object with custom tuple
		// keys would be lost if the standard reconciler took ownership.
		pieces := strings.Split(roleObject, "/")
		if len(pieces) == 4 && pieces[1] == account.Origin && pieces[2] == account.Name &&
			(pieces[3] == owner || pieces[3] == member) &&
			tuple.GetObject() == strings.TrimPrefix(pieces[0], "role:")+":"+account.Origin+"/"+account.Name {
			unsupportedAccountLink = roleObject
			return
		}
		scope, ok := strings.CutPrefix(roleObject, prefix)
		if !ok {
			return
		}
		namespace, role, ok := strings.Cut(scope, "/")
		if !ok || (role != owner && role != member) || len(validation.IsDNS1123Label(namespace)) != 0 {
			return
		}
		if link := (namespaceRole{namespace: namespace, role: role}).link(cluster); tuple.GetRelation() == link.GetRelation() && tuple.GetObject() == link.GetObject() {
			links[roleObject] = legacyRole{namespace: namespace, role: role, conditional: tuple.GetCondition() != nil}
		}
	}); err != nil {
		return nil, fmt.Errorf("reading legacy role links: %w", err)
	}

	if unsupportedAccountLink != "" {
		return nil, fmt.Errorf("legacy account role link %s uses an unsupported object type or relation", unsupportedAccountLink)
	}

	var grants []legacyGrant
	for roleObject, role := range links {
		assignees, err := b.readTuples(ctx, account.StoreID, &fga.ReadRequestTupleKey{Object: roleObject, Relation: "assignee"})
		if err != nil {
			return nil, fmt.Errorf("reading legacy assignees for %s: %w", roleObject, err)
		}
		for _, assignee := range assignees {
			user, ok := strings.CutPrefix(assignee.GetUser(), "user:")
			if !ok || user == "" || user == "*" || strings.Contains(user, "#") || role.conditional || assignee.GetCondition() != nil || assignee.Validate() != nil {
				return nil, fmt.Errorf("legacy assignee on %s cannot be represented as a user role binding", roleObject)
			}
			grants = append(grants, legacyGrant{namespace: role.namespace, role: role.role, user: user})
		}
	}
	return grants, nil
}

func (grant legacyGrant) ensureBinding(ctx context.Context, target ctrlruntimeclient.Client) error {
	name := pmauthorization.GrantBindingName(grant.role, grant.user)
	var desired, current ctrlruntimeclient.Object
	if grant.namespace == "" {
		desired = pmauthorization.NewBinding(name, grant.role, grant.user)
		current = &rbacv1.ClusterRoleBinding{}
	} else {
		desired = pmauthorization.NewNamespaceBinding(grant.namespace, name, grant.role, grant.user)
		current = &rbacv1.RoleBinding{}
	}
	labels := desired.GetLabels()
	labels[pmauthorization.ManagedByLabel] = "authorization-migration"
	desired.SetLabels(labels)
	if err := target.Create(ctx, desired); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating grant binding %s: %w", ctrlruntimeclient.ObjectKeyFromObject(desired), err)
	}
	key := ctrlruntimeclient.ObjectKeyFromObject(desired)
	if err := target.Get(ctx, key, current); err != nil {
		return fmt.Errorf("verifying grant binding %s: %w", key, err)
	}

	var role string
	var subjects []rbacv1.Subject
	switch binding := current.(type) {
	case *rbacv1.ClusterRoleBinding:
		role, _ = pmauthorization.RoleOf(binding)
		subjects = binding.Subjects
	case *rbacv1.RoleBinding:
		role, _ = pmauthorization.NamespaceRoleOf(binding)
		subjects = binding.Subjects
	}
	if role != grant.role || !current.GetDeletionTimestamp().IsZero() || !slices.Contains(subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: grant.user}) {
		return fmt.Errorf("grant binding %s does not match the legacy grant", key)
	}
	return nil
}
