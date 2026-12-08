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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := catalogScheme(t)
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, pmauthorizationv1alpha1.AddToScheme(s))
	require.NoError(t, rbacv1.AddToScheme(s))
	return s
}

// reconcileUntilStable runs the reconciler like the controller would, re-reading
// the assignment between passes, until the assignment is gone or n passes have run.
func reconcileUntilStable(t *testing.T, r *Reconciler, c ctrlruntimeclient.Client, cluster, name string, n int) {
	t.Helper()
	for range n {
		var g pmauthorizationv1alpha1.RoleAssignment
		err := c.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, &g)
		if apierrors.IsNotFound(err) {
			return
		}
		require.NoError(t, err)
		require.NoError(t, r.Reconcile(t.Context(), c, cluster, &g))
	}
}

func accountInfo() *pmcorev1alpha1.AccountInfo {
	return &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
}

func TestReconcileRBACLifecycle(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newRoleAssignment("g", "alice", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	source := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g).Build()
	target := fake.NewClientBuilder().WithScheme(s).WithObjects(accountInfo()).Build()
	r := &Reconciler{Backend: "rbac", Workspaces: AllFrom(func(name string) (ctrlruntimeclient.Client, error) {
		// The projection target is the assignment's own logical cluster.
		require.Equal(t, "account-cluster", name)
		return target, nil
	})}
	reconcileUntilStable(t, r, source, "account-cluster", "g", 3)
	require.NoError(t, source.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
	require.Contains(t, g.Finalizers, pmauthorizationv1alpha1.RoleAssignmentFinalizer)
	require.True(t, meta.IsStatusConditionTrue(g.Status.Conditions, "Reconciled"))
	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, target.List(ctx, &bindings))
	require.Len(t, bindings.Items, 1)

	// Deleting the assignment is the revocation.
	require.NoError(t, source.Delete(ctx, g))
	reconcileUntilStable(t, r, source, "account-cluster", "g", 2)
	require.True(t, apierrors.IsNotFound(source.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)))
	require.NoError(t, target.List(ctx, &bindings))
	require.Empty(t, bindings.Items)
}

func TestOwnerInheritanceAndRevocation(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	makeClient := func(objects ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
		return fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&pmauthorizationv1alpha1.RoleAssignment{}).WithObjects(objects...).Build()
	}
	g := newRoleAssignment("owner", "alice", owner)
	childInfo := accountInfo()
	childInfo.Spec.Account = pmcorev1alpha1.AccountLocation{Name: "child", OriginClusterId: "org", GeneratedClusterId: "child"}
	childInfo.Spec.ParentAccount = &pmcorev1alpha1.AccountLocation{GeneratedClusterId: "org"}
	org := makeClient(accountInfo(), g)
	child := makeClient(childInfo)
	accounts := &aggregate{[]ctrlruntimeclient.Client{org}}
	r := &Reconciler{Backend: "rbac", Accounts: accounts, Workspaces: AllFrom(reach(map[string]ctrlruntimeclient.Client{"org": org, "child": child}))}
	// A child refresh before the ancestor is finalized must confer no access.
	require.NoError(t, r.syncInherited(ctx, "child"))
	var pending rbacv1.ClusterRoleBinding
	require.True(t, apierrors.IsNotFound(child.Get(ctx, ctrlruntimeclient.ObjectKey{Name: InheritedOwnersBinding}, &pending)))
	reconcileUntilStable(t, r, org, "org", "owner", 2)
	// The child account appears after the owner's assignment has reconciled:
	// its own refresh brings the inherited owners.
	accounts.workspaces = append(accounts.workspaces, child)
	controller := RoleAssignmentController{Reconciler: r}
	require.NoError(t, controller.refresh(ctx, "child"))
	var binding rbacv1.ClusterRoleBinding
	key := ctrlruntimeclient.ObjectKey{Name: InheritedOwnersBinding}
	require.NoError(t, child.Get(ctx, key, &binding))
	require.Len(t, binding.Subjects, 1)
	require.Equal(t, "alice", binding.Subjects[0].Name)
	require.NoError(t, org.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "owner"}, g))
	require.NoError(t, org.Delete(ctx, g))
	reconcileUntilStable(t, r, org, "org", "owner", 2)
	require.True(t, apierrors.IsNotFound(child.Get(ctx, key, &binding)))
}

func TestChildAssignmentManagesNamedAccountInParent(t *testing.T) {
	s := testScheme(t)
	for _, role := range []string{member, owner} {
		t.Run(role, func(t *testing.T) {
			ctx := t.Context()
			g := newRoleAssignment("assignment", "alice", role)
			info := accountInfo()
			info.Spec.Account = pmcorev1alpha1.AccountLocation{Name: "team", OriginClusterId: "org"}
			info.Spec.ParentAccount = &pmcorev1alpha1.AccountLocation{GeneratedClusterId: "org"}
			child := fake.NewClientBuilder().WithScheme(s).WithObjects(g, info).WithStatusSubresource(g).Build()
			parent := fake.NewClientBuilder().WithScheme(s).WithObjects(accountInfo()).Build()
			r := &Reconciler{Backend: "rbac", Accounts: &aggregate{[]ctrlruntimeclient.Client{child, parent}}, Workspaces: AllFrom(func(name string) (ctrlruntimeclient.Client, error) {
				if name == "org" {
					return parent, nil
				}
				require.Equal(t, "team", name)
				return child, nil
			})}
			reconcileUntilStable(t, r, child, "team", g.Name, 3)
			var binding rbacv1.ClusterRoleBinding
			key := ctrlruntimeclient.ObjectKey{Name: "authz-poc-" + string(g.UID)}
			require.NoError(t, parent.Get(ctx, key, &binding))
			require.Equal(t, "alice", binding.Subjects[0].Name)
			var projected rbacv1.ClusterRole
			require.NoError(t, parent.Get(ctx, ctrlruntimeclient.ObjectKey{Name: binding.RoleRef.Name}, &projected))
			for _, rule := range projected.Rules {
				if len(rule.Resources) > 0 {
					require.Equal(t, []string{"team"}, rule.ResourceNames)
					require.Equal(t, []string{"accounts"}, rule.Resources)
				}
			}
			require.True(t, allows(projected.Rules, "core.platform-mesh.io", "accounts", "patch"))
			require.Equal(t, role == owner, allows(projected.Rules, "core.platform-mesh.io", "accounts", "delete"))
			require.NoError(t, child.Delete(ctx, g))
			reconcileUntilStable(t, r, child, "team", g.Name, 2)
			require.True(t, apierrors.IsNotFound(parent.Get(ctx, key, &binding)))
		})
	}
}

func TestPermissionsRefreshWithholdsVerbAndRecovers(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newRoleAssignment("assignment", "member", member)
	group := "fixture.example"
	p := permissions("p", group, map[string]pmprovidersv1alpha1.ResourcePermissions{"item." + group: {DefaultPermissions: pmprovidersv1alpha1.DefaultPermissions{Patch: "member or owner"}}})
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g, accountInfo(), binding(group, group, "cluster", bound(group, "items")), resourceSchema(group, "items", "item"), p).Build()
	r := &Reconciler{Backend: "rbac", Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })}
	controller := RoleAssignmentController{Reconciler: r}
	require.NoError(t, controller.refresh(ctx, "cluster"))
	require.NoError(t, controller.refresh(ctx, "cluster"))
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "assignment"}, g))
	condition := meta.FindStatusCondition(g.Status.Conditions, "Reconciled")
	require.NotNil(t, condition)
	require.Equal(t, metav1.ConditionFalse, condition.Status)
	require.Equal(t, "PermissionNotExpressible", condition.Reason)
	require.Contains(t, condition.Message, "patch item.fixture.example")
	var role rbacv1.ClusterRole
	key := ctrlruntimeclient.ObjectKey{Name: RoleName(member)}
	require.NoError(t, c.Get(ctx, key, &role))
	require.False(t, allows(role.Rules, group, "items", "patch"))
	require.True(t, allows(role.Rules, group, "items", "get"))
	require.NoError(t, c.Delete(ctx, p))
	require.NoError(t, controller.refresh(ctx, "cluster"))
	require.NoError(t, c.Get(ctx, key, &role))
	require.True(t, allows(role.Rules, group, "items", "patch"))
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "assignment"}, g))
	require.True(t, meta.IsStatusConditionTrue(g.Status.Conditions, "Reconciled"))
}

func TestReconcileDeletedWithoutFinalizerIsIgnored(t *testing.T) {
	s := testScheme(t)
	g := newRoleAssignment("g", "alice", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	g.Finalizers = []string{"other"}
	g.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(g).Build()
	r := &Reconciler{Backend: "rbac", Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) {
		t.Fatal("projected an assignment this controller never owned")
		return nil, nil
	})}
	require.NoError(t, r.Reconcile(t.Context(), c, "account-cluster", g))
}

func fgaAccountInfo(store string) *pmcorev1alpha1.AccountInfo {
	return &pmcorev1alpha1.AccountInfo{
		ObjectMeta: metav1.ObjectMeta{Name: "account"},
		Spec: pmcorev1alpha1.AccountInfoSpec{
			FGA:     pmcorev1alpha1.FGAInfo{Store: pmcorev1alpha1.StoreInfo{Id: store}},
			Account: pmcorev1alpha1.AccountLocation{Name: "team-a", OriginClusterId: "org-cluster"},
		},
	}
}

const (
	ownerRole   = "role:core_platform-mesh_io_account/org-cluster/team-a/owner"
	memberRole  = "role:core_platform-mesh_io_account/org-cluster/team-a/member"
	teamAccount = "core_platform-mesh_io_account:org-cluster/team-a"
)

// The assignment lands in the organization's store as main's role tuples, which
// pm-openfga-authz-webhook evaluates with the generated model.
func TestReconcileFGAProjectsIntoOrgStore(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newRoleAssignment("g", "alice@example.com", pmauthorizationv1alpha1.RoleAssignmentRoleOwner)
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g, fgaAccountInfo("store-acme")).Build()
	m := newRecordingOrgStore()
	r := &Reconciler{Backend: "openfga", FGA: &FGA{Client: m}, Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })}
	reconcileUntilStable(t, r, c, "team-a-cluster", "g", 3)
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
	require.True(t, meta.IsStatusConditionTrue(g.Status.Conditions, "Reconciled"))
	require.True(t, m.has("store-acme", "user:alice@example.com", "assignee", ownerRole))
	require.True(t, m.has("store-acme", ownerRole+"#assignee", "owner", teamAccount))
	require.Len(t, m.tuples, 2, "no parent or other PoC tuples")

	require.NoError(t, c.Delete(ctx, g))
	reconcileUntilStable(t, r, c, "team-a-cluster", "g", 2)
	require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)))
	require.False(t, m.has("store-acme", "user:alice@example.com", "assignee", ownerRole))
	require.False(t, m.has("store-acme", ownerRole+"#assignee", "owner", teamAccount))
}

// OpenFGA tuples are not per assignment: revoking one of two assignments of the same
// role to the same user keeps the access.
func TestReconcileFGAKeepsSharedAssignment(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	first := newRoleAssignment("first", "alice@example.com", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	second := newRoleAssignment("second", "alice@example.com", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(first, second).WithObjects(first, second, fgaAccountInfo("store-acme")).Build()
	m := newRecordingOrgStore()
	r := &Reconciler{Backend: "openfga", FGA: &FGA{Client: m}, Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })}
	reconcileUntilStable(t, r, c, "team-a-cluster", "first", 3)
	reconcileUntilStable(t, r, c, "team-a-cluster", "second", 3)

	require.NoError(t, c.Delete(ctx, first))
	reconcileUntilStable(t, r, c, "team-a-cluster", "first", 2)
	require.True(t, m.has("store-acme", "user:alice@example.com", "assignee", memberRole), "revoked although another assignment holds it")

	require.NoError(t, c.Delete(ctx, second))
	reconcileUntilStable(t, r, c, "team-a-cluster", "second", 2)
	require.False(t, m.has("store-acme", "user:alice@example.com", "assignee", memberRole))
}

func TestReconcileFGAWaitsForTheStore(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newRoleAssignment("g", "alice@example.com", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g, fgaAccountInfo("")).Build()
	m := newRecordingOrgStore()
	r := &Reconciler{Backend: "openfga", FGA: &FGA{Client: m}, Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })}
	require.NoError(t, r.Reconcile(ctx, c, "team-a-cluster", g)) // finalizer
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
	require.ErrorIs(t, r.Reconcile(ctx, c, "team-a-cluster", g), ErrStorePending)
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
	require.Equal(t, "StorePending", meta.FindStatusCondition(g.Status.Conditions, "Reconciled").Reason)
	require.Empty(t, m.requests)
}

// A workspace being torn down may lose its AccountInfo before its assignments are
// released; pm-openfga-operator's account terminator removes the tuples.
func TestReconcileFGAReleasesWithoutAccountInfo(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newRoleAssignment("g", "alice@example.com", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	g.Finalizers = []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g).Build()
	require.NoError(t, c.Delete(ctx, g))
	m := newRecordingOrgStore()
	r := &Reconciler{Backend: "openfga", FGA: &FGA{Client: m}, Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })}
	reconcileUntilStable(t, r, c, "team-a-cluster", "g", 2)
	require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)))
	require.Empty(t, m.requests)
}

// During teardown the core export can stop reaching the workspace before the
// assignment is released. A revocation must not get stuck on it; a grant waits.
func TestReconcileWithoutCoreAccess(t *testing.T) {
	for _, deleting := range []bool{true, false} {
		t.Run(fmt.Sprintf("deleting=%v", deleting), func(t *testing.T) {
			ctx := t.Context()
			s := testScheme(t)
			g := newRoleAssignment("g", "alice", member)
			g.Finalizers = []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g).Build()
			if deleting {
				require.NoError(t, c.Delete(ctx, g))
			}
			require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
			workspaces := AllFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })
			workspaces.Core = reach(nil)
			r := &Reconciler{Backend: "rbac", Workspaces: workspaces}
			err := r.Reconcile(ctx, c, "team", g)
			if !deleting {
				require.ErrorIs(t, err, multicluster.ErrClusterNotFound)
				return
			}
			require.NoError(t, err)
			require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)), "the revoked assignment is released")
		})
	}
}

// An assignment outside an account workspace (e.g. in root:orgs) is never projected.
func TestReconcileRequiresAccountWorkspace(t *testing.T) {
	for _, backend := range []string{"rbac", "openfga"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			s := testScheme(t)
			g := newRoleAssignment("g", "alice", pmauthorizationv1alpha1.RoleAssignmentRoleOwner)
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g).Build()
			target := fake.NewClientBuilder().WithScheme(s).Build()
			m := newRecordingOrgStore()
			r := &Reconciler{Backend: backend, FGA: &FGA{Client: m}, Workspaces: AllFrom(func(string) (ctrlruntimeclient.Client, error) { return target, nil })}
			require.NoError(t, r.Reconcile(ctx, c, "orgs-cluster", g)) // finalizer
			require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
			require.Error(t, r.Reconcile(ctx, c, "orgs-cluster", g))
			require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
			require.Equal(t, "AccountInfoPending", meta.FindStatusCondition(g.Status.Conditions, "Reconciled").Reason)
			require.Empty(t, m.requests)
			var bindings rbacv1.ClusterRoleBindingList
			require.NoError(t, target.List(ctx, &bindings))
			require.Empty(t, bindings.Items)

			// Deleting such an assignment releases it without a backend write.
			require.NoError(t, c.Delete(ctx, g))
			reconcileUntilStable(t, r, c, "orgs-cluster", "g", 2)
			require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)))
		})
	}
}

// Policies are listed wherever the system export is bound and each is written
// back through its own workspace.
func TestReconcilePoliciesUsesEachPolicysWorkspace(t *testing.T) {
	s := testScheme(t)
	policy := func(cluster string) *pmcorev1alpha1.APIExportPolicy { //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
		return &pmcorev1alpha1.APIExportPolicy{ //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
			ObjectMeta: metav1.ObjectMeta{Name: "provider", UID: types.UID("policy-" + cluster), Annotations: map[string]string{"kcp.io/cluster": cluster}},
			Spec:       pmcorev1alpha1.APIExportPolicySpec{APIExportRef: pmcorev1alpha1.APIExportRef{ClusterPath: "provider", Name: "export"}, AllowPathExpressions: []string{":root:orgs:*"}},
		}
	}
	workspace := func(cluster string) ctrlruntimeclient.Client {
		p := policy(cluster)
		return fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(p).WithObjects(p).Build()
	}
	orgs, other := workspace("orgs"), workspace("other")
	provider := fake.NewClientBuilder().WithScheme(s).Build()
	account := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: pmcorev1alpha1.AccountInfoSpec{Account: pmcorev1alpha1.AccountLocation{Path: "root:orgs:a", GeneratedClusterId: "c-a"}}}
	r := Reconciler{
		Backend:  "rbac",
		Accounts: fake.NewClientBuilder().WithScheme(s).WithObjects(account).Build(),
		Policies: &aggregate{[]ctrlruntimeclient.Client{orgs, other}},
		Workspaces: Workspaces{
			System:        reach(map[string]ctrlruntimeclient.Client{"orgs": orgs, "other": other}),
			Authorization: reach(map[string]ctrlruntimeclient.Client{"provider": provider}),
		},
	}
	for range 3 {
		require.NoError(t, r.ReconcilePolicies(t.Context()))
	}
	for _, c := range []ctrlruntimeclient.Client{orgs, other} {
		var p pmcorev1alpha1.APIExportPolicy //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
		require.NoError(t, c.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "provider"}, &p))
		require.Contains(t, p.Finalizers, policyFinalizer)
		require.True(t, meta.IsStatusConditionTrue(p.Status.Conditions, "Reconciled"))
	}
	var roles rbacv1.ClusterRoleList
	require.NoError(t, provider.List(t.Context(), &roles))
	require.Len(t, roles.Items, 2, "one bind role per policy")
}

type failingLister struct{ err error }

func (l failingLister) List(context.Context, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
	return l.err
}

func TestReconcilePoliciesReportsListingFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		r    Reconciler
	}{
		{"listing fails", Reconciler{Policies: failingLister{fmt.Errorf("API unavailable")}}},
		{"listing not configured", Reconciler{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			require.Error(t, test.r.ReconcilePolicies(t.Context()))
		})
	}
}

func TestUnfinalizedAssignmentCannotPreserveTuples(t *testing.T) {
	g := newRoleAssignment("existing", "alice", member)
	other := newRoleAssignment("pending", "alice", member)
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(g, other).Build()
	shared, err := sharedTuples(t.Context(), c, g)
	require.NoError(t, err)
	require.Equal(t, sharedRoleAssignmentTuples{}, shared)
	other.Finalizers = []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}
	require.NoError(t, c.Update(t.Context(), other))
	shared, err = sharedTuples(t.Context(), c, g)
	require.NoError(t, err)
	require.Equal(t, sharedRoleAssignmentTuples{Assignment: true, RoleLink: true}, shared)
}
