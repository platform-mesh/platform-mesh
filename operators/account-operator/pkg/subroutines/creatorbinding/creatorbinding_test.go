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

package creatorbinding_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/creatorbinding"
	"go.platform-mesh.io/account-operator/pkg/subroutines/mocks"
	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

type fixture struct {
	ctx     context.Context
	account *pmcorev1alpha1.Account
	parent  ctrlruntimeclient.Client
	child   ctrlruntimeclient.Client
	sub     *creatorbinding.CreatorBinding
}

// newFixture wires a parent workspace holding the Account's Workspace, reached
// through the multicluster manager, and the account's own workspace, reached
// through ClientFor.
func newFixture(t *testing.T, phase kcpcorev1alpha1.LogicalClusterPhaseType, withWorkspace bool, assignments ...ctrlruntimeclient.Object) fixture {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, rbacv1.AddToScheme(s))
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(s))
	require.NoError(t, kcpapisv1alpha2.AddToScheme(s))
	creator := "creator@example.com"
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "a", UID: "account"}, Spec: pmcorev1alpha1.AccountSpec{Creator: &creator}}
	parentBuilder := fake.NewClientBuilder().WithScheme(s)
	if withWorkspace {
		ws := &kcptenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: kcptenancyv1alpha1.WorkspaceSpec{Cluster: "account-cluster"}, Status: kcptenancyv1alpha1.WorkspaceStatus{Phase: phase}}
		parentBuilder = parentBuilder.WithObjects(ws)
	}
	parent := parentBuilder.Build()
	child := fake.NewClientBuilder().WithScheme(s).WithObjects(assignments...).Build()

	parentCluster := mocks.NewCluster(t)
	parentCluster.EXPECT().GetClient().Return(parent).Maybe()
	mgr := mocks.NewManager(t)
	mgr.EXPECT().GetCluster(mock.Anything, multicluster.ClusterName("parent-cluster")).Return(parentCluster, nil).Maybe()
	return fixture{
		ctx:     mccontext.WithCluster(t.Context(), "parent-cluster"),
		account: account,
		parent:  parent,
		child:   child,
		sub: &creatorbinding.CreatorBinding{Manager: mgr, ClientFor: func(cluster string) (ctrlruntimeclient.Client, error) {
			require.Equal(t, "account-cluster", cluster)
			return child, nil
		}},
	}
}

// authorizationAPIBinding is what a workspace has once its roles are role bindings.
func authorizationAPIBinding() *kcpapisv1alpha2.APIBinding {
	return &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: pmauthorization.GroupName},
		Spec: kcpapisv1alpha2.APIBindingSpec{Reference: kcpapisv1alpha2.BindingReference{
			Export: &kcpapisv1alpha2.ExportBindingReference{Name: pmauthorization.GroupName, Path: "root:platform-mesh-system"},
		}},
	}
}

func TestCreatorBinding(t *testing.T) {
	for _, tc := range []struct {
		name      string
		workspace bool
		phase     kcpcorev1alpha1.LogicalClusterPhaseType
		bound     bool
		previous  bool
		pending   bool
	}{
		{name: "missing workspace", pending: true},
		{name: "scheduling", workspace: true, phase: kcpcorev1alpha1.LogicalClusterPhaseScheduling, pending: true},
		{name: "initializing", workspace: true, phase: kcpcorev1alpha1.LogicalClusterPhaseInitializing},
		{name: "ready", workspace: true, phase: kcpcorev1alpha1.LogicalClusterPhaseReady, bound: true},
		{name: "ready with roles not imported yet", workspace: true, phase: kcpcorev1alpha1.LogicalClusterPhaseReady, pending: true},
		{name: "deleted creator binding stays deleted", workspace: true, phase: kcpcorev1alpha1.LogicalClusterPhaseReady, previous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var objs []ctrlruntimeclient.Object
			if tc.bound {
				objs = append(objs, authorizationAPIBinding())
			}
			f := newFixture(t, tc.phase, tc.workspace, objs...)
			if tc.previous {
				f.account.Annotations = map[string]string{pmauthorization.CreatorPublishedAnnotation: "true"}
			}
			res, err := f.sub.Process(f.ctx, f.account)
			require.NoError(t, err)
			require.Equal(t, tc.pending, res.IsStopWithRequeue())
			var binding rbacv1.ClusterRoleBinding
			err = f.child.Get(f.ctx, ctrlruntimeclient.ObjectKey{Name: creatorbinding.BindingName}, &binding)
			if tc.pending || tc.previous {
				require.True(t, apierrors.IsNotFound(err))
				return
			}
			require.NoError(t, err)
			role, ok := pmauthorization.RoleOf(&binding)
			require.True(t, ok)
			require.Equal(t, pmauthorization.Owner, role)
			require.Equal(t, []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: "creator@example.com"}}, binding.Subjects)
			require.Equal(t, "true", binding.Labels[pmauthorization.CreatorLabel])
			require.Equal(t, "true", f.account.Annotations[pmauthorization.CreatorPublishedAnnotation])
		})
	}
}

func TestExistingCreatorBinding(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		deleting   bool
		want       bool
	}{
		{name: "expected creator", user: "creator@example.com", want: true},
		{name: "different user", user: "someone-else@example.com"},
		{name: "terminating", user: "creator@example.com", deleting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := pmauthorization.NewBinding(creatorbinding.BindingName, pmauthorization.Owner, tc.user)
			binding.Labels[pmauthorization.CreatorLabel] = "true"
			if tc.deleting {
				now := metav1.Now()
				binding.DeletionTimestamp = &now
				binding.Finalizers = []string{"test.platform-mesh.io/hold"}
			}
			f := newFixture(t, kcpcorev1alpha1.LogicalClusterPhaseReady, true, binding, authorizationAPIBinding())
			_, err := f.sub.Process(f.ctx, f.account)
			if tc.want {
				require.NoError(t, err)
				require.Equal(t, "true", f.account.Annotations[pmauthorization.CreatorPublishedAnnotation])
			} else {
				require.Error(t, err)
				require.NotContains(t, f.account.Annotations, pmauthorization.CreatorPublishedAnnotation)
			}
		})
	}
}
