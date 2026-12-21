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
	"testing"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func importTestAssignments(t *testing.T, backend *openFGA, info *pmcorev1alpha1.AccountInfo, target ctrlruntimeclient.Client) error {
	t.Helper()
	return ImportLegacyRoleAssignments(t.Context(), backend.client, backend.objectType, allFrom(reach(map[string]ctrlruntimeclient.Client{
		info.Spec.Account.GeneratedClusterId: target,
	})), []pmauthorization.LegacyWorkspace{{
		Cluster: info.Spec.Account.GeneratedClusterId, Origin: info.Spec.Account.OriginClusterId,
		Name: info.Spec.Account.Name, StoreID: info.Spec.FGA.Store.Id,
	}})
}

func TestImportLegacyRoleAssignments(t *testing.T) {
	info := fgaAccountInfo("store")
	account, err := accountFromInfo(info)
	require.NoError(t, err)
	store := newRecordingOrgStore()
	backend := NewFGA(store, "").(*openFGA)
	cluster := info.Spec.Account.GeneratedClusterId
	creator, accountLink := backend.tuples(account, "creator@example.com", owner)
	orphan, _ := backend.tuples(account, "revoked@example.com", member)
	namespace := namespaceRole{namespace: "team", role: member}
	namespaceGrant := &fga.TupleKey{User: "user:alice@example.com", Relation: "assignee", Object: namespace.roleObject(cluster)}
	siblingGrant := &fga.TupleKey{User: "user:bob@example.com", Relation: "assignee", Object: namespace.roleObject("another-workspace")}
	for _, tuple := range []*fga.TupleKey{creator, accountLink, orphan, namespaceGrant, namespace.link(cluster), siblingGrant, namespace.link("another-workspace")} {
		store.tuples[storeTupleID("store", tuple)] = tuple
	}
	target := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(info).Build()

	for range 2 {
		require.NoError(t, importTestAssignments(t, backend, info, target))
		var accounts rbacv1.ClusterRoleBindingList
		require.NoError(t, target.List(t.Context(), &accounts))
		require.Len(t, accounts.Items, 1)
		require.Equal(t, pmauthorization.RoleAssignmentBindingName(owner, "creator@example.com"), accounts.Items[0].Name)
		require.Equal(t, "creator@example.com", accounts.Items[0].Subjects[0].Name)
		var namespaces rbacv1.RoleBindingList
		require.NoError(t, target.List(t.Context(), &namespaces))
		require.Len(t, namespaces.Items, 1)
		require.Equal(t, "team", namespaces.Items[0].Namespace)
		require.Equal(t, "alice@example.com", namespaces.Items[0].Subjects[0].Name)
		require.Len(t, store.tuples, 7)
	}
}

func TestImportLegacyRoleAssignmentsRejectsUnrepresentableGrants(t *testing.T) {
	info := fgaAccountInfo("store")
	account, err := accountFromInfo(info)
	require.NoError(t, err)
	store := newRecordingOrgStore()
	backend := NewFGA(store, "").(*openFGA)
	tuple, link := backend.tuples(account, "*", member)
	for _, tuple := range []*fga.TupleKey{tuple, link} {
		store.tuples[storeTupleID("store", tuple)] = tuple
	}
	target := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(info).Build()

	require.ErrorContains(t, importTestAssignments(t, backend, info, target), "cannot be represented")
	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, target.List(t.Context(), &bindings))
	require.Empty(t, bindings.Items)
	require.Len(t, store.tuples, 2)
}

func TestImportLegacyRoleAssignmentsChecksExistingBinding(t *testing.T) {
	info := fgaAccountInfo("store")
	account, err := accountFromInfo(info)
	require.NoError(t, err)
	store := newRecordingOrgStore()
	backend := NewFGA(store, "").(*openFGA)
	tuple, link := backend.tuples(account, "alice@example.com", member)
	for _, key := range []*fga.TupleKey{tuple, link} {
		store.tuples[storeTupleID("store", key)] = key
	}
	name := pmauthorization.RoleAssignmentBindingName(member, "alice@example.com")
	collision := pmauthorization.NewBinding(name, member, "bob@example.com")
	target := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(info, collision).Build()
	require.ErrorContains(t, importTestAssignments(t, backend, info, target), "does not match the legacy role assignment")
	var found rbacv1.ClusterRoleBinding
	require.NoError(t, target.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, &found))
	require.Equal(t, collision.Subjects, found.Subjects)
}

func TestImportLegacyWorkspaceInventory(t *testing.T) {
	info := fgaAccountInfo("store")
	target := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(info).Build()
	workspaces := allFrom(reach(map[string]ctrlruntimeclient.Client{"team-workspace": target, "different-workspace": target}))
	store := newRecordingOrgStore()

	workspace := pmauthorization.LegacyWorkspace{
		Cluster: info.Spec.Account.GeneratedClusterId, Origin: info.Spec.Account.OriginClusterId,
		Name: info.Spec.Account.Name, StoreID: info.Spec.FGA.Store.Id,
	}
	require.NoError(t, ImportLegacyRoleAssignments(t.Context(), store, "", workspaces, []pmauthorization.LegacyWorkspace{workspace}))
	workspace.StoreID = "different-store"
	require.ErrorContains(t, ImportLegacyRoleAssignments(t.Context(), store, "", workspaces, []pmauthorization.LegacyWorkspace{workspace}), "different store")
	workspace.Cluster = "different-workspace"
	require.ErrorContains(t, ImportLegacyRoleAssignments(t.Context(), store, "", workspaces, []pmauthorization.LegacyWorkspace{workspace}), "does not identify the account")
}

func TestLegacyNamespaceAndChildAccountCanShareName(t *testing.T) {
	ctx := t.Context()
	parent := fgaAccountInfo("store")
	child := fgaAccountInfo("store")
	child.Spec.Account.OriginClusterId = parent.Spec.Account.GeneratedClusterId
	child.Spec.Account.GeneratedClusterId = "child-workspace"
	c1 := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(parent).Build()
	c2 := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(child).Build()
	store := newRecordingOrgStore()
	workspace := func(info *pmcorev1alpha1.AccountInfo) pmauthorization.LegacyWorkspace {
		a := info.Spec.Account
		return pmauthorization.LegacyWorkspace{Cluster: a.GeneratedClusterId, Origin: a.OriginClusterId, Name: a.Name, StoreID: info.Spec.FGA.Store.Id}
	}
	parentCluster := parent.Spec.Account.GeneratedClusterId
	namespace := namespaceRole{namespace: child.Spec.Account.Name, role: owner}
	link := namespace.link(parentCluster)
	user := &fga.TupleKey{User: "user:oidc.alice", Relation: "assignee", Object: namespace.roleObject(parentCluster)}
	store.tuples[storeTupleID("store", link)] = link
	store.tuples[storeTupleID("store", user)] = user
	clients := allFrom(reach(map[string]ctrlruntimeclient.Client{parentCluster: c1, "child-workspace": c2}))
	require.NoError(t, ImportLegacyRoleAssignments(ctx, store, "", clients, []pmauthorization.LegacyWorkspace{workspace(parent), workspace(child)}))
	var binding rbacv1.RoleBinding
	key := ctrlruntimeclient.ObjectKey{Namespace: namespace.namespace, Name: pmauthorization.RoleAssignmentBindingName(owner, "oidc.alice")}
	require.NoError(t, c1.Get(ctx, key, &binding))
	require.Equal(t, "oidc.alice", binding.Subjects[0].Name)
	require.Equal(t, 1, store.scans)
}
