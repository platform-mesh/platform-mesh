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

package roleassignments_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/golang-commons/jwt"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/roleassignments"
	"go.platform-mesh.io/iam-service/pkg/roles"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

const accountWorkspace = "root:orgs:org-a"

type workspaces map[string]ctrlruntimeclient.Client

func (w workspaces) New(_ context.Context, path multicluster.ClusterName) (ctrlruntimeclient.Client, error) {
	if c, ok := w[string(path)]; ok {
		return c, nil
	}
	return nil, errors.New("unknown workspace " + string(path))
}

type idm map[string]bool

func (i idm) UserByMail(_ context.Context, email string) (*graph.User, error) {
	if i[email] {
		return &graph.User{Email: email}, nil
	}
	return nil, nil
}

func account() graph.ResourceContext {
	return graph.ResourceContext{Group: "core.platform-mesh.io", Kind: "Account", Resource: &graph.Resource{Name: "org-a"}, AccountPath: "root:orgs"}
}

func assignment(name, user, role string) *rbacv1.ClusterRoleBinding {
	return pmauthorization.NewBinding(name, role, user)
}

func setup(t *testing.T, known idm, objects ...ctrlruntimeclient.Object) (context.Context, *roleassignments.Service, ctrlruntimeclient.Client) {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, rbacv1.AddToScheme(s))
	require.NoError(t, pmkeycloakv1alpha1.AddToScheme(s))
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objects...).Build()
	retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
	require.NoError(t, err)
	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)
	ctx := logger.SetLoggerInContext(t.Context(), log)
	clients := workspaces{accountWorkspace: c}
	return ctx, roleassignments.New(clients, clients, nil, known, retriever), c
}

func TestAssignCreatesAssignmentInAccountWorkspace(t *testing.T) {
	ctx, svc, c := setup(t, idm{"alice@example.com": true})
	changes := []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"member"}}}
	result, err := svc.AssignRolesToUsers(ctx, account(), changes, nil)
	require.NoError(t, err)
	require.True(t, result.Success, result.Errors)
	require.Equal(t, 1, result.AssignedCount)

	var g rbacv1.ClusterRoleBinding
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: roleassignments.AssignmentName("member", "alice@example.com")}, &g))
	require.Equal(t, []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: "alice@example.com"}}, g.Subjects)
	require.Equal(t, pmauthorization.RoleName(pmauthorization.Member), g.RoleRef.Name)
	require.Equal(t, "iam-service", g.Labels[pmauthorization.ManagedByLabel])

	// Assigning again is idempotent.
	result, err = svc.AssignRolesToUsers(ctx, account(), changes, nil)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Zero(t, result.AssignedCount)
}

func TestAssignWhilePreviousAssignmentIsTerminating(t *testing.T) {
	const user = "alice@example.com"
	terminating := assignment(roleassignments.AssignmentName("member", user), user, "member")
	terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	terminating.Finalizers = []string{"test.platform-mesh.io/projector"}
	ctx, svc, _ := setup(t, idm{}, terminating)
	result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: user, Roles: []string{"member"}}}, nil)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.NotEmpty(t, result.Errors)
	require.Zero(t, result.AssignedCount)
}

func TestAssignSkipsRoleHeldThroughAnotherAssignment(t *testing.T) {
	ctx, svc, c := setup(t, idm{}, assignment("creator", "alice@example.com", "owner"))
	result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"owner"}}}, nil)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Zero(t, result.AssignedCount)
	var list rbacv1.ClusterRoleBindingList
	require.NoError(t, c.List(ctx, &list))
	require.Len(t, list.Items, 1)
}

func TestAssignRejectsUnknownRole(t *testing.T) {
	ctx, svc, c := setup(t, idm{})
	result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"admin"}}}, nil)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Len(t, result.Errors, 1)
	var list rbacv1.ClusterRoleBindingList
	require.NoError(t, c.List(ctx, &list))
	require.Empty(t, list.Items)
}

func TestAssignInvitesUnknownUserThroughKeycloakExport(t *testing.T) {
	ctx, _, _ := setup(t, idm{})
	bindingScheme := runtime.NewScheme()
	require.NoError(t, rbacv1.AddToScheme(bindingScheme))
	bindings := fake.NewClientBuilder().WithScheme(bindingScheme).Build()
	inviteScheme := runtime.NewScheme()
	require.NoError(t, pmkeycloakv1alpha1.AddToScheme(inviteScheme))
	inviteClient := fake.NewClientBuilder().WithScheme(inviteScheme).Build()
	retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
	require.NoError(t, err)
	svc := roleassignments.New(workspaces{accountWorkspace: bindings}, workspaces{accountWorkspace: inviteClient}, nil, idm{}, retriever)

	const email = "new@example.com"
	result, err := svc.AssignRolesToUsers(ctx, account(), nil, []*graph.InviteInput{{Email: email, Roles: []string{"member"}}})
	require.NoError(t, err)
	require.True(t, result.Success, result.Errors)
	require.Equal(t, 1, result.AssignedCount)
	var inviteList pmkeycloakv1alpha1.InviteList
	require.NoError(t, inviteClient.List(ctx, &inviteList))
	require.Len(t, inviteList.Items, 1)
	require.Equal(t, email, inviteList.Items[0].Spec.Email)
	var binding rbacv1.ClusterRoleBinding
	require.NoError(t, bindings.Get(ctx, ctrlruntimeclient.ObjectKey{Name: roleassignments.AssignmentName("member", email)}, &binding))
	require.Equal(t, email, binding.Subjects[0].Name)
}

func TestUnsupportedResource(t *testing.T) {
	ctx, svc, _ := setup(t, idm{})
	ns := graph.ResourceContext{Group: "", Kind: "ConfigMap", Resource: &graph.Resource{Name: "default"}, AccountPath: accountWorkspace}
	_, err := svc.AssignRolesToUsers(ctx, ns, nil, nil)
	require.ErrorIs(t, err, roleassignments.ErrUnsupportedResource)
	_, err = svc.GetRoles(ctx, ns)
	require.ErrorIs(t, err, roleassignments.ErrUnsupportedResource)
	_, err = svc.ListUsersWithRoleCounts(ctx, ns, nil, nil)
	require.ErrorIs(t, err, roleassignments.ErrUnsupportedResource)
	_, err = svc.RemoveRole(ctx, ns, graph.RemoveRoleInput{UserID: "a", Role: "member"})
	require.ErrorIs(t, err, roleassignments.ErrUnsupportedResource)
}

func TestListUsersGroupsAndFiltersRoles(t *testing.T) {
	revoked := assignment("revoked", "carol@example.com", "member")
	revoked.Finalizers = []string{"example.com/finalizer"}
	revoked.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	ctx, svc, _ := setup(t, idm{},
		assignment("creator", "alice@example.com", "owner"),
		assignment("alice-member", "alice@example.com", "member"),
		assignment("bob-member", "bob@example.com", "member"),
		revoked,
	)
	listing, err := svc.ListUsersWithRoleCounts(ctx, account(), nil, []string{"owner"})
	require.NoError(t, err)
	require.Len(t, listing.Users, 2, "revoking assignments must not be listed")
	require.Equal(t, "alice@example.com", listing.Users[0].User.Email)
	require.Len(t, listing.Users[0].Roles, 2)
	require.Equal(t, "bob@example.com", listing.Users[1].User.Email)

	require.Len(t, listing.RoleCounts, 1)
	require.Equal(t, 1, listing.RoleCounts[0].Count)
}

func TestListUsersWithRoleCountsFiltersIndependently(t *testing.T) {
	ctx, svc, _ := setup(t, idm{},
		assignment("creator", "alice@example.com", "owner"),
		assignment("alice-member", "alice@example.com", "member"),
		assignment("alice-duplicate", "alice@example.com", "member"),
		assignment("bob-member", "bob@example.com", "member"),
	)
	result, err := svc.ListUsersWithRoleCounts(ctx, account(), []string{"owner"}, []string{"member"})
	require.NoError(t, err)
	require.Len(t, result.Users, 1)
	require.Equal(t, "alice@example.com", result.Users[0].User.Email)
	require.Len(t, result.Users[0].Roles, 1)
	require.Equal(t, "owner", result.Users[0].Roles[0].ID)
	require.Len(t, result.RoleCounts, 1)
	require.Equal(t, "Member", result.RoleCounts[0].Role.DisplayName)
	require.Equal(t, 2, result.RoleCounts[0].Count)

	ctx, svc, _ = setup(t, idm{})
	result, err = svc.ListUsersWithRoleCounts(ctx, account(), nil, []string{"owner"})
	require.NoError(t, err)
	require.Empty(t, result.Users)
	require.Len(t, result.RoleCounts, 1)
	require.Zero(t, result.RoleCounts[0].Count)
}

func TestRemoveRoleDeletesEveryMatchingAssignment(t *testing.T) {
	ctx, svc, c := setup(t, idm{},
		assignment("creator", "alice@example.com", "owner"),
		assignment(roleassignments.AssignmentName("owner", "alice@example.com"), "alice@example.com", "owner"),
		assignment("alice-member", "alice@example.com", "member"),
	)
	result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.True(t, result.WasAssigned)
	var list rbacv1.ClusterRoleBindingList
	require.NoError(t, c.List(ctx, &list))
	require.Len(t, list.Items, 1)
	require.Equal(t, pmauthorization.RoleName(pmauthorization.Member), list.Items[0].RoleRef.Name)

	result, err = svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.False(t, result.WasAssigned)
}

func TestRemoveRoleRejectsUnknownRole(t *testing.T) {
	ctx, svc, _ := setup(t, idm{})
	result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "admin"})
	require.NoError(t, err)
	require.False(t, result.Success)
	require.NotNil(t, result.Error)
}

func TestAssignmentNameIsStableAndValid(t *testing.T) {
	name := roleassignments.AssignmentName("owner", "alice@example.com")
	require.Equal(t, name, roleassignments.AssignmentName("owner", "alice@example.com"))
	require.NotEqual(t, name, roleassignments.AssignmentName("owner", "bob@example.com"))
	require.Regexp(t, `^owner-[0-9a-f]{16}$`, name)
}

func TestGetRolesReturnsCatalog(t *testing.T) {
	ctx, svc, _ := setup(t, idm{})
	got, err := svc.GetRoles(ctx, account())
	require.NoError(t, err)
	ids := make([]string, 0, len(got))
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	require.ElementsMatch(t, []string{"owner", "member"}, ids)
}

func TestWorkspaceUnavailable(t *testing.T) {
	ctx, svc, _ := setup(t, idm{})
	other := account()
	other.Resource = &graph.Resource{Name: "missing"}
	_, err := svc.ListUsersWithRoleCounts(ctx, other, nil, []string{"owner"})
	require.Error(t, err)
	_, err = svc.AssignRolesToUsers(ctx, other, nil, nil)
	require.Error(t, err)
	_, err = svc.RemoveRole(ctx, other, graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
	require.Error(t, err)
}

func TestBackendFailuresAreReported(t *testing.T) {
	s := runtime.NewScheme()
	require.NoError(t, rbacv1.AddToScheme(s))
	require.NoError(t, pmkeycloakv1alpha1.AddToScheme(s))
	failing := errors.New("kcp unavailable")
	for _, test := range []struct {
		name  string
		funcs interceptor.Funcs
		run   func(context.Context, *roleassignments.Service) (bool, error)
	}{
		{
			name: "list during assign",
			funcs: interceptor.Funcs{List: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *roleassignments.Service) (bool, error) {
				_, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"member"}}}, nil)
				return false, err
			},
		},
		{
			name: "create during assign",
			funcs: interceptor.Funcs{Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *roleassignments.Service) (bool, error) {
				result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"member"}}}, []*graph.InviteInput{{Email: "new@example.com", Roles: []string{"member"}}})
				return result.Success, err
			},
		},
		{
			name: "list during remove",
			funcs: interceptor.Funcs{List: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *roleassignments.Service) (bool, error) {
				result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
				return result.Success, err
			},
		},
		{
			name: "delete during remove",
			funcs: interceptor.Funcs{Delete: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.DeleteOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *roleassignments.Service) (bool, error) {
				result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
				return result.Success, err
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(s).WithObjects(assignment("creator", "alice@example.com", "owner")).WithInterceptorFuncs(test.funcs).Build()
			retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
			require.NoError(t, err)
			log, err := logger.New(logger.DefaultConfig())
			require.NoError(t, err)
			ctx := logger.SetLoggerInContext(t.Context(), log)
			clients := workspaces{accountWorkspace: c}
			svc := roleassignments.New(clients, clients, nil, idm{}, retriever)
			success, err := test.run(ctx, svc)
			require.False(t, success && err == nil, "failure was not reported")
		})
	}
}

func TestBlankInviteDoesNotCreateAssignment(t *testing.T) {
	for _, email := range []string{"", "  "} {
		ctx, svc, c := setup(t, idm{})
		result, err := svc.AssignRolesToUsers(ctx, account(), nil, []*graph.InviteInput{{Email: email, Roles: []string{"owner"}}})
		require.NoError(t, err)
		require.False(t, result.Success)
		require.Zero(t, result.AssignedCount)
		var list rbacv1.ClusterRoleBindingList
		require.NoError(t, c.List(ctx, &list))
		require.Empty(t, list.Items)
	}
}

func TestRemoveRolePreservesOtherBindingSubjects(t *testing.T) {
	binding := assignment("shared", "alice@example.com", "member")
	bob := rbacv1.Subject{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: "bob@example.com"}
	team := rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "alice@example.com"}
	binding.Subjects = append(binding.Subjects, bob, team)
	inherited := assignment("inherited", "ignored@example.com", "member")
	inherited.Labels[pmauthorization.InheritedLabel] = "true"
	ctx, svc, c := setup(t, idm{}, binding, inherited)
	listing, err := svc.ListUsersWithRoleCounts(ctx, account(), nil, []string{"member"})
	require.NoError(t, err)
	require.Len(t, listing.RoleCounts, 1)
	require.Equal(t, 2, listing.RoleCounts[0].Count)
	result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "member"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.True(t, result.WasAssigned)
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding))
	require.Equal(t, []rbacv1.Subject{bob, team}, binding.Subjects)
	listing, err = svc.ListUsersWithRoleCounts(ctx, account(), nil, nil)
	require.NoError(t, err)
	require.Len(t, listing.Users, 1)
	require.Equal(t, bob.Name, listing.Users[0].User.Email)
}

func TestNamespaceAssignmentLifecycle(t *testing.T) {
	const user = "alice@example.com"
	const other = "bob@example.com"
	sibling := pmauthorization.NewNamespaceBinding("sibling", "other", pmauthorization.Member, user)
	accountGrant := assignment("account-grant", user, pmauthorization.Member)
	ctx, svc, c := setup(t, idm{user: true}, sibling, accountGrant)
	namespace := graph.ResourceContext{Kind: "Namespace", Resource: &graph.Resource{Name: "team"}, AccountPath: accountWorkspace}
	catalog, err := svc.GetRoles(ctx, namespace)
	require.NoError(t, err)
	require.Len(t, catalog, 2)

	result, err := svc.AssignRolesToUsers(ctx, namespace, []*graph.UserRoleChange{{UserID: user, Roles: []string{pmauthorization.Member}}}, nil)
	require.NoError(t, err)
	require.True(t, result.Success, result.Errors)
	require.Equal(t, 1, result.AssignedCount)
	listing, err := svc.ListUsersWithRoleCounts(ctx, namespace, []string{pmauthorization.Member}, []string{pmauthorization.Member})
	require.NoError(t, err)
	require.Len(t, listing.RoleCounts, 1)
	require.Equal(t, 1, listing.RoleCounts[0].Count)
	require.Len(t, listing.Users, 1)
	require.Equal(t, user, listing.Users[0].User.Email)

	var binding rbacv1.RoleBinding
	key := ctrlruntimeclient.ObjectKey{Namespace: "team", Name: roleassignments.AssignmentName(pmauthorization.Member, user)}
	require.NoError(t, c.Get(ctx, key, &binding))
	require.Equal(t, pmauthorization.NamespaceRoleName(pmauthorization.Member), binding.RoleRef.Name)
	binding.Subjects = append(binding.Subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: other})
	require.NoError(t, c.Update(ctx, &binding))

	removed, err := svc.RemoveRole(ctx, namespace, graph.RemoveRoleInput{UserID: user, Role: pmauthorization.Member})
	require.NoError(t, err)
	require.True(t, removed.Success)
	require.True(t, removed.WasAssigned)
	require.NoError(t, c.Get(ctx, key, &binding))
	require.Len(t, binding.Subjects, 1)
	require.Equal(t, other, binding.Subjects[0].Name)
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(sibling), sibling))
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(accountGrant), accountGrant))
}

func TestAssignmentUsernameDependsOnBackend(t *testing.T) {
	for _, tc := range []struct {
		name, storeID string
		want          bool
	}{
		{name: "kube preserves colons", want: true},
		{name: "OpenFGA rejects colons", storeID: "store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, bindings := setup(t, idm{})
			s := runtime.NewScheme()
			require.NoError(t, pmcorev1alpha1.AddToScheme(s))
			require.NoError(t, kcpcorev1alpha1.AddToScheme(s))
			info := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
			info.Spec.Organization.GeneratedClusterId = "org"
			info.Spec.FGA.Store.Id = tc.storeID
			cluster := &kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}}
			cluster.Status.Phase = kcpcorev1alpha1.LogicalClusterPhaseReady
			core := fake.NewClientBuilder().WithScheme(s).WithObjects(info, cluster).Build()

			retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
			require.NoError(t, err)
			svc := roleassignments.New(workspaces{accountWorkspace: bindings}, nil,
				workspaces{accountWorkspace: core, "org": core}, idm{}, retriever)

			res, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{
				{UserID: "oidc:alice", Roles: []string{pmauthorization.Member}},
				{UserID: "bob@example.com", Roles: []string{pmauthorization.Member}},
			}, nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, res.Success)
			bindingsList := &rbacv1.ClusterRoleBindingList{}
			require.NoError(t, bindings.List(ctx, bindingsList))
			if tc.want {
				require.Equal(t, 2, res.AssignedCount)
				require.Len(t, bindingsList.Items, 2)
			} else {
				require.Equal(t, 1, res.AssignedCount)
				require.Contains(t, res.Errors[0], "cannot be represented as an OpenFGA user")
				require.Len(t, bindingsList.Items, 1)
				require.Equal(t, "bob@example.com", bindingsList.Items[0].Subjects[0].Name)
			}
		})
	}
}

func TestGetMyRoles(t *testing.T) {
	const user = "alice@example.com"
	const childWorkspace = accountWorkspace + ":child"
	terminating := assignment("revoked", user, pmauthorization.Owner)
	terminating.Finalizers = []string{"example.com/finalizer"}
	terminating.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	childAccount := graph.ResourceContext{Group: "core.platform-mesh.io", Kind: "Account", Resource: &graph.Resource{Name: "child"}, AccountPath: accountWorkspace}
	namespace := graph.ResourceContext{Kind: "Namespace", Resource: &graph.Resource{Name: "team"}, AccountPath: childWorkspace}

	for _, tc := range []struct {
		name          string
		rctx          graph.ResourceContext
		parent, child []ctrlruntimeclient.Object
		want          []string
	}{
		{name: "no roles", rctx: childAccount, child: []ctrlruntimeclient.Object{assignment("bob", "bob@example.com", "owner")}, want: []string{}},
		{name: "direct member", rctx: childAccount, child: []ctrlruntimeclient.Object{assignment("a", user, "member")}, want: []string{"member"}},
		{name: "owner is a member", rctx: childAccount, child: []ctrlruntimeclient.Object{assignment("a", user, "owner")}, want: []string{"owner", "member"}},
		{name: "revoked role", rctx: childAccount, child: []ctrlruntimeclient.Object{terminating}, want: []string{}},
		{name: "parent owner", rctx: childAccount, parent: []ctrlruntimeclient.Object{assignment("a", user, "owner")}, want: []string{"owner", "member"}},
		{name: "parent member is not inherited", rctx: childAccount, parent: []ctrlruntimeclient.Object{assignment("a", user, "member")}, want: []string{}},
		{name: "namespace member", rctx: namespace, child: []ctrlruntimeclient.Object{pmauthorization.NewNamespaceBinding("team", "a", "member", user)}, want: []string{"member"}},
		{name: "other namespace", rctx: namespace, child: []ctrlruntimeclient.Object{pmauthorization.NewNamespaceBinding("other", "a", "owner", user)}, want: []string{}},
		{name: "namespace inherits account member", rctx: namespace, child: []ctrlruntimeclient.Object{assignment("a", user, "member")}, want: []string{"member"}},
		{name: "namespace inherits ancestor owner", rctx: namespace, parent: []ctrlruntimeclient.Object{assignment("a", user, "owner")}, want: []string{"owner", "member"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, parent := setup(t, idm{}, tc.parent...)
			_, _, child := setup(t, idm{}, tc.child...)
			s := runtime.NewScheme()
			require.NoError(t, pmcorev1alpha1.AddToScheme(s))
			parentInfo := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
			childInfo := parentInfo.DeepCopy()
			childInfo.Spec.ParentAccount = &pmcorev1alpha1.AccountLocation{GeneratedClusterId: "parent-cluster"}
			core := workspaces{
				"parent-cluster": fake.NewClientBuilder().WithScheme(s).WithObjects(parentInfo).Build(),
				childWorkspace:   fake.NewClientBuilder().WithScheme(s).WithObjects(childInfo).Build(),
			}
			retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
			require.NoError(t, err)
			svc := roleassignments.New(workspaces{"parent-cluster": parent, childWorkspace: child}, nil, core, idm{}, retriever)

			_, err = svc.GetMyRoles(ctx, tc.rctx)
			require.Error(t, err, "a caller without a token was accepted")

			ctx = context.WithValue(ctx, keys.WebTokenCtxKey, jwt.WebToken{ParsedAttributes: jwt.ParsedAttributes{Mail: user}})
			got, err := svc.GetMyRoles(ctx, tc.rctx)
			require.NoError(t, err)
			ids := make([]string, 0, len(got))
			for _, role := range got {
				ids = append(ids, role.ID)
			}
			require.Equal(t, tc.want, ids)
		})
	}
}
