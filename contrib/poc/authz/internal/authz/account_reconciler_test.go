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

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := catalogScheme(t)
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, rbacv1.AddToScheme(s))
	return s
}

// allFrom returns Workspaces that serve every export with one ClientFor.
func allFrom(clientFor ClientFor) Workspaces {
	return Workspaces{Authorization: clientFor, Core: clientFor, Providers: clientFor}
}

type fakeFGA func(context.Context, *pmcorev1alpha1.AccountInfo, []rbacv1.ClusterRoleBinding) error

func (f fakeFGA) Sync(ctx context.Context, info *pmcorev1alpha1.AccountInfo, bindings []rbacv1.ClusterRoleBinding) error {
	return f(ctx, info, bindings)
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

func TestReconcileWorkspaceWithoutAccountInfoOrStore(t *testing.T) {
	for _, tc := range []struct {
		name           string
		missingCluster bool
		info           *pmcorev1alpha1.AccountInfo
		wantErr        error
	}{
		{name: "unengaged workspace", missingCluster: true},
		{name: "not an account workspace"},
		{name: "store pending", info: fgaAccountInfo(""), wantErr: errStorePending},
		{name: "store ready", info: fgaAccountInfo("org-store")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testScheme(t)
			assigned := pmauthorization.NewBinding("member", member, "alice")
			b := fake.NewClientBuilder().WithScheme(s).WithObjects(assigned)
			if tc.info != nil {
				b.WithObjects(tc.info)
			}
			c := b.Build()
			called := false
			r := AccountReconciler{Backend: pmauthorization.BackendOpenFGA, FGA: fakeFGA(func(_ context.Context, info *pmcorev1alpha1.AccountInfo, bindings []rbacv1.ClusterRoleBinding) error {
				require.Equal(t, tc.info.Spec, info.Spec)
				require.Len(t, bindings, 1)
				require.Equal(t, assigned.Name, bindings[0].Name)
				called = true
				return tc.wantErr
			}), Workspaces: allFrom(func(string) (ctrlruntimeclient.Client, error) {
				if tc.missingCluster {
					return nil, multicluster.ErrClusterNotFound
				}
				return c, nil
			})}
			require.ErrorIs(t, r.reconcileWorkspace(t.Context(), "cluster"), tc.wantErr)
			require.Equal(t, tc.info != nil, called)
			var roles rbacv1.ClusterRoleList
			require.NoError(t, c.List(t.Context(), &roles))
			require.Empty(t, roles.Items)
		})
	}
}

func TestReconcileWorkspaceCoreAccessDuringTeardown(t *testing.T) {
	denied := apierrors.NewForbidden(schema.GroupResource{Group: pmcorev1alpha1.GroupName, Resource: "accountinfos"}, "account", fmt.Errorf("access denied"))
	for _, tc := range []struct {
		name    string
		hasInfo bool
		wantErr error
	}{
		{name: "deleted workspace"},
		{name: "live workspace", hasInfo: true, wantErr: denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testScheme(t)
			core := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
				Get: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectKey, ctrlruntimeclient.Object, ...ctrlruntimeclient.GetOption) error {
					return denied
				},
			}).Build()
			var accounts Lister = fake.NewClientBuilder().WithScheme(s).Build()
			if tc.hasInfo {
				accounts = accountWorkspace(s, "cluster", "")
			}
			r := AccountReconciler{Accounts: accounts, Workspaces: Workspaces{Core: reach(map[string]ctrlruntimeclient.Client{"cluster": core})}}
			require.ErrorIs(t, r.reconcileWorkspace(t.Context(), "cluster"), tc.wantErr)
		})
	}
}

func TestPermissionsRefreshWithholdsVerbAndRecovers(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	group := "fixture.example"
	p := permissions("p", group, map[string]pmprovidersv1alpha1.ResourcePermissions{"item." + group: {DefaultPermissions: pmprovidersv1alpha1.DefaultPermissions{Patch: "member or owner"}}})
	c := accountWorkspace(s, "cluster", "", binding(group, group, "cluster", bound(group, "items")), resourceSchema(group, "items", "item"), p)
	r := AccountReconciler{Backend: pmauthorization.BackendKube, Workspaces: allFrom(func(string) (ctrlruntimeclient.Client, error) { return c, nil })}
	require.NoError(t, r.reconcileWorkspace(ctx, "cluster"))
	var role rbacv1.ClusterRole
	key := ctrlruntimeclient.ObjectKey{Name: pmauthorization.RoleName(member)}
	require.NoError(t, c.Get(ctx, key, &role))
	require.Contains(t, role.Annotations[notExpressibleAnnotation], "patch item.fixture.example")
	require.False(t, allows(role.Rules, group, "items", "patch"))
	require.True(t, allows(role.Rules, group, "items", "get"))
	require.NoError(t, c.Delete(ctx, p))
	require.NoError(t, r.reconcileWorkspace(ctx, "cluster"))
	require.NoError(t, c.Get(ctx, key, &role))
	require.True(t, allows(role.Rules, group, "items", "patch"))
	require.NotContains(t, role.Annotations, notExpressibleAnnotation)
}
