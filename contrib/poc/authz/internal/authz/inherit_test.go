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
	"fmt"
	"testing"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
	"github.com/stretchr/testify/require"
	authorization "go.platform-mesh.io/apis/authorization/v1alpha1"
	core "go.platform-mesh.io/apis/core/v1alpha1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestDescendantsInheritOnlyFinalizedOwnerAssignments(t *testing.T) {
	ctx := t.Context()
	scheme := catalogScheme(t)
	require.NoError(t, authorization.AddToScheme(scheme))
	require.NoError(t, core.AddToScheme(scheme))
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
	require.NoError(t, rbacv1.AddToScheme(scheme))
	workspace := func(parent, child string, objects ...client.Object) client.Client {
		info := &core.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
		if parent != "" {
			info.Spec.ParentAccount = &core.AccountLocation{GeneratedClusterId: parent}
		}
		objects = append(objects, info)
		if child != "" {
			meta := metav1.ObjectMeta{Name: child}
			objects = append(objects, &core.Account{ObjectMeta: meta}, &kcptenancyv1alpha1.Workspace{ObjectMeta: meta, Spec: kcptenancyv1alpha1.WorkspaceSpec{Cluster: child}})
		}
		return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
	}
	alice := newRoleAssignment("alice", "alice", owner)
	bob := newRoleAssignment("bob", "bob", member)
	bob.Finalizers = []string{authorization.RoleAssignmentFinalizer}
	org := workspace("", "payments", alice, bob)
	payments := workspace("org", "sandbox")
	sandbox := workspace("payments", "")
	clients := map[string]client.Client{"org": org, "payments": payments, "sandbox": sandbox}
	r := Reconciler{ClientFor: func(name string) (client.Client, error) {
		if c := clients[name]; c != nil {
			return c, nil
		}
		return nil, fmt.Errorf("unknown cluster %q", name)
	}}
	check := func(inherit bool) {
		t.Helper()
		require.NoError(t, r.SyncInheritance(ctx, "org"))
		for _, c := range []client.Client{payments, sandbox} {
			var binding rbacv1.ClusterRoleBinding
			err := c.Get(ctx, client.ObjectKey{Name: InheritedOwnersBinding}, &binding)
			if !inherit {
				require.True(t, apierrors.IsNotFound(err))
				continue
			}
			require.NoError(t, err)
			require.Equal(t, RoleName(owner), binding.RoleRef.Name)
			require.Equal(t, []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: "alice"}}, binding.Subjects)
		}
	}
	check(false)
	require.NoError(t, org.Get(ctx, client.ObjectKeyFromObject(alice), alice))
	alice.Finalizers = []string{authorization.RoleAssignmentFinalizer}
	require.NoError(t, org.Update(ctx, alice))
	check(true)
	require.NoError(t, org.Delete(ctx, alice))
	check(false)
}
