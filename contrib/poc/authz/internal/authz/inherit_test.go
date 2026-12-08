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

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// aggregate lists across workspaces, as an export's aggregate cache does.
// Appending a workspace models the cache learning about it.
type aggregate struct{ workspaces []ctrlruntimeclient.Client }

func (a *aggregate) List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
	var all []runtime.Object
	for _, c := range a.workspaces {
		l, ok := list.DeepCopyObject().(ctrlruntimeclient.ObjectList)
		if !ok {
			return fmt.Errorf("unexpected list %T", list)
		}
		if err := c.List(ctx, l, opts...); err != nil {
			return err
		}
		items, err := meta.ExtractList(l)
		if err != nil {
			return err
		}
		all = append(all, items...)
	}
	return meta.SetList(list, all)
}

// accountWorkspace returns a workspace holding the AccountInfo of the account
// in cluster, a child of parent unless parent is empty.
func accountWorkspace(s *runtime.Scheme, cluster, parent string, objects ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	info := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
	info.Spec.Account = pmcorev1alpha1.AccountLocation{Name: cluster, GeneratedClusterId: cluster}
	if parent != "" {
		info.Spec.ParentAccount = &pmcorev1alpha1.AccountLocation{GeneratedClusterId: parent}
	}
	objects = append(objects, info)
	return fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&pmauthorizationv1alpha1.RoleAssignment{}).WithObjects(objects...).Build()
}

func TestDescendantsInheritOnlyFinalizedOwnerAssignments(t *testing.T) {
	ctx := t.Context()
	scheme := catalogScheme(t)
	require.NoError(t, pmauthorizationv1alpha1.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	require.NoError(t, rbacv1.AddToScheme(scheme))
	alice := newRoleAssignment("alice", "alice", owner)
	bob := newRoleAssignment("bob", "bob", member)
	bob.Finalizers = []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}
	org := accountWorkspace(scheme, "org", "", alice, bob)
	payments := accountWorkspace(scheme, "payments", "org")
	sandbox := accountWorkspace(scheme, "sandbox", "payments")
	r := Reconciler{
		Workspaces: AllFrom(reach(map[string]ctrlruntimeclient.Client{"org": org, "payments": payments, "sandbox": sandbox})),
		Accounts:   &aggregate{[]ctrlruntimeclient.Client{org, payments, sandbox}},
	}
	check := func(inherit bool) {
		t.Helper()
		require.NoError(t, r.SyncInheritance(ctx, "org"))
		for _, c := range []ctrlruntimeclient.Client{payments, sandbox} {
			var binding rbacv1.ClusterRoleBinding
			err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: InheritedOwnersBinding}, &binding)
			if !inherit {
				require.True(t, apierrors.IsNotFound(err))
				continue
			}
			require.NoError(t, err)
			require.Equal(t, RoleName(owner), binding.RoleRef.Name)
			require.Equal(t, "true", binding.Labels[ManagedLabel])
			require.Equal(t, []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: "alice"}}, binding.Subjects)
		}
	}
	check(false)
	require.NoError(t, org.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(alice), alice))
	alice.Finalizers = []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}
	require.NoError(t, org.Update(ctx, alice))
	check(true)
	require.NoError(t, org.Delete(ctx, alice))
	check(false)
}

func TestChildClustersFromAccountInfos(t *testing.T) {
	s := testScheme(t)
	org := accountWorkspace(s, "org", "")
	a := accountWorkspace(s, "a", "org")
	b := accountWorkspace(s, "b", "org")
	grandchild := accountWorkspace(s, "a-1", "a")
	other := accountWorkspace(s, "other", "")
	r := Reconciler{Accounts: &aggregate{[]ctrlruntimeclient.Client{org, b, a, grandchild, other}}}
	for _, test := range []struct {
		cluster string
		want    []string
	}{
		{"org", []string{"a", "b"}},
		{"a", []string{"a-1"}},
		{"a-1", nil},
		{"unknown", nil},
	} {
		t.Run(test.cluster, func(t *testing.T) {
			got, err := r.childClusters(t.Context(), test.cluster)
			require.NoError(t, err)
			require.Equal(t, test.want, got)
		})
	}
	_, err := (&Reconciler{}).childClusters(t.Context(), "org")
	require.Error(t, err, "without an account listing descendants would be skipped silently")
}
