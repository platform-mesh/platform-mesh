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

package grants_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/grants"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/roles"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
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

func grant(name, user, role string) *pmcorev1alpha1.AuthorizationGrant {
	return &pmcorev1alpha1.AuthorizationGrant{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: pmcorev1alpha1.AuthorizationGrantSpec{Subject: pmcorev1alpha1.GrantSubject{Kind: "User", Name: user}, RoleRef: role}}
}

func setup(t *testing.T, known idm, objects ...ctrlruntimeclient.Object) (context.Context, *grants.Service, ctrlruntimeclient.Client) {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, pmkeycloakv1alpha1.AddToScheme(s))
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objects...).Build()
	retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
	require.NoError(t, err)
	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)
	ctx := logger.SetLoggerInContext(t.Context(), log)
	return ctx, grants.New(workspaces{accountWorkspace: c}, known, retriever), c
}

func TestAssignCreatesGrantInAccountWorkspace(t *testing.T) {
	ctx, svc, c := setup(t, idm{"alice@example.com": true})
	changes := []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"member"}}}
	result, err := svc.AssignRolesToUsers(ctx, account(), changes, nil)
	require.NoError(t, err)
	require.True(t, result.Success, result.Errors)
	require.Equal(t, 1, result.AssignedCount)

	var g pmcorev1alpha1.AuthorizationGrant
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: grants.GrantName("member", "alice@example.com")}, &g))
	require.Equal(t, pmcorev1alpha1.GrantSubject{Kind: "User", Name: "alice@example.com"}, g.Spec.Subject)
	require.Equal(t, "member", g.Spec.RoleRef)
	require.Equal(t, "iam-service", g.Labels[grants.ManagedByLabel])

	// Assigning again is idempotent.
	result, err = svc.AssignRolesToUsers(ctx, account(), changes, nil)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Zero(t, result.AssignedCount)
}

func TestAssignSkipsRoleHeldThroughAnotherGrant(t *testing.T) {
	ctx, svc, c := setup(t, idm{}, grant("creator", "alice@example.com", "owner"))
	result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"owner"}}}, nil)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Zero(t, result.AssignedCount)
	var list pmcorev1alpha1.AuthorizationGrantList
	require.NoError(t, c.List(ctx, &list))
	require.Len(t, list.Items, 1)
}

func TestAssignRejectsUnknownRole(t *testing.T) {
	ctx, svc, c := setup(t, idm{})
	result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"admin"}}}, nil)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Len(t, result.Errors, 1)
	var list pmcorev1alpha1.AuthorizationGrantList
	require.NoError(t, c.List(ctx, &list))
	require.Empty(t, list.Items)
}

func TestAssignInvitesUnknownUser(t *testing.T) {
	ctx, svc, c := setup(t, idm{})
	invites := []*graph.InviteInput{{Email: "new@example.com", Roles: []string{"member"}}}
	result, err := svc.AssignRolesToUsers(ctx, account(), nil, invites)
	require.NoError(t, err)
	require.True(t, result.Success, result.Errors)
	require.Equal(t, 1, result.AssignedCount)
	var inviteList pmkeycloakv1alpha1.InviteList
	require.NoError(t, c.List(ctx, &inviteList))
	require.Len(t, inviteList.Items, 1)
	require.Equal(t, "new@example.com", inviteList.Items[0].Spec.Email)
}

func TestUnsupportedResource(t *testing.T) {
	ctx, svc, _ := setup(t, idm{})
	ns := graph.ResourceContext{Group: "", Kind: "Namespace", Resource: &graph.Resource{Name: "default"}, AccountPath: accountWorkspace}
	_, err := svc.AssignRolesToUsers(ctx, ns, nil, nil)
	require.ErrorIs(t, err, grants.ErrUnsupportedResource)
	_, err = svc.ListUsers(ctx, ns, nil)
	require.ErrorIs(t, err, grants.ErrUnsupportedResource)
	_, err = svc.RemoveRole(ctx, ns, graph.RemoveRoleInput{UserID: "a", Role: "member"})
	require.ErrorIs(t, err, grants.ErrUnsupportedResource)
}

func TestListUsersGroupsAndFiltersRoles(t *testing.T) {
	revoked := grant("revoked", "carol@example.com", "member")
	revoked.Finalizers = []string{pmcorev1alpha1.AuthorizationGrantFinalizer}
	revoked.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	ctx, svc, _ := setup(t, idm{},
		grant("creator", "alice@example.com", "owner"),
		grant("alice-member", "alice@example.com", "member"),
		grant("bob-member", "bob@example.com", "member"),
		revoked,
	)
	users, err := svc.ListUsers(ctx, account(), nil)
	require.NoError(t, err)
	require.Len(t, users, 2, "revoking grants must not be listed")
	require.Equal(t, "alice@example.com", users[0].User.Email)
	require.Len(t, users[0].Roles, 2)
	require.Equal(t, "bob@example.com", users[1].User.Email)

	owners, err := svc.CountUsersForRole(ctx, account(), "owner")
	require.NoError(t, err)
	require.Equal(t, 1, owners)
}

func TestRemoveRoleDeletesEveryMatchingGrant(t *testing.T) {
	ctx, svc, c := setup(t, idm{},
		grant("creator", "alice@example.com", "owner"),
		grant(grants.GrantName("owner", "alice@example.com"), "alice@example.com", "owner"),
		grant("alice-member", "alice@example.com", "member"),
	)
	result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
	require.NoError(t, err)
	require.True(t, result.Success)
	require.True(t, result.WasAssigned)
	var list pmcorev1alpha1.AuthorizationGrantList
	require.NoError(t, c.List(ctx, &list))
	require.Len(t, list.Items, 1)
	require.Equal(t, "member", list.Items[0].Spec.RoleRef)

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

func TestGrantNameIsStableAndValid(t *testing.T) {
	name := grants.GrantName("owner", "alice@example.com")
	require.Equal(t, name, grants.GrantName("owner", "alice@example.com"))
	require.NotEqual(t, name, grants.GrantName("owner", "bob@example.com"))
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
	_, err := svc.ListUsers(ctx, other, nil)
	require.Error(t, err)
	_, err = svc.CountUsersForRole(ctx, other, "owner")
	require.Error(t, err)
	_, err = svc.AssignRolesToUsers(ctx, other, nil, nil)
	require.Error(t, err)
	_, err = svc.RemoveRole(ctx, other, graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
	require.Error(t, err)
}

func TestBackendFailuresAreReported(t *testing.T) {
	s := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, pmkeycloakv1alpha1.AddToScheme(s))
	failing := errors.New("kcp unavailable")
	for _, test := range []struct {
		name  string
		funcs interceptor.Funcs
		run   func(context.Context, *grants.Service) (bool, error)
	}{
		{
			name: "list during assign",
			funcs: interceptor.Funcs{List: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *grants.Service) (bool, error) {
				_, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"member"}}}, nil)
				return false, err
			},
		},
		{
			name: "create during assign",
			funcs: interceptor.Funcs{Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *grants.Service) (bool, error) {
				result, err := svc.AssignRolesToUsers(ctx, account(), []*graph.UserRoleChange{{UserID: "alice@example.com", Roles: []string{"member"}}}, []*graph.InviteInput{{Email: "new@example.com", Roles: []string{"member"}}})
				return result.Success, err
			},
		},
		{
			name: "list during remove",
			funcs: interceptor.Funcs{List: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *grants.Service) (bool, error) {
				result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
				return result.Success, err
			},
		},
		{
			name: "delete during remove",
			funcs: interceptor.Funcs{Delete: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.DeleteOption) error {
				return failing
			}},
			run: func(ctx context.Context, svc *grants.Service) (bool, error) {
				result, err := svc.RemoveRole(ctx, account(), graph.RemoveRoleInput{UserID: "alice@example.com", Role: "owner"})
				return result.Success, err
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(s).WithObjects(grant("creator", "alice@example.com", "owner")).WithInterceptorFuncs(test.funcs).Build()
			retriever, err := roles.NewFileBasedRolesRetriever("../../input/roles.yaml")
			require.NoError(t, err)
			log, err := logger.New(logger.DefaultConfig())
			require.NoError(t, err)
			ctx := logger.SetLoggerInContext(t.Context(), log)
			svc := grants.New(workspaces{accountWorkspace: c}, idm{}, retriever)
			success, err := test.run(ctx, svc)
			require.False(t, success && err == nil, "failure was not reported")
		})
	}
}
