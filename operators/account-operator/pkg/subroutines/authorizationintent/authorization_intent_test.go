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

package authorizationintent_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/authorizationintent"
	"go.platform-mesh.io/account-operator/pkg/subroutines/mocks"
	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

type fixture struct {
	ctx     context.Context
	account *pmcorev1alpha1.Account
	parent  ctrlruntimeclient.Client
	child   ctrlruntimeclient.Client
	sub     *authorizationintent.AuthorizationIntent
}

// newFixture wires a parent workspace holding the Account's Workspace, reached
// through the multicluster manager, and the account's own workspace, reached
// through ClientFor.
func newFixture(t *testing.T, phase kcpcorev1alpha1.LogicalClusterPhaseType, withWorkspace bool, assignments ...ctrlruntimeclient.Object) fixture {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, pmauthorizationv1alpha1.AddToScheme(s))
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(s))
	creator := "creator@example.com"
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "a", UID: "account"}, Spec: pmcorev1alpha1.AccountSpec{Creator: &creator}}
	parentBuilder := fake.NewClientBuilder().WithScheme(s)
	if withWorkspace {
		ws := &kcptenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: kcptenancyv1alpha1.WorkspaceSpec{Cluster: "account-cluster"}, Status: kcptenancyv1alpha1.WorkspaceStatus{Phase: phase}}
		parentBuilder = parentBuilder.WithObjects(ws)
	}
	parent := parentBuilder.Build()
	child := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&pmauthorizationv1alpha1.RoleAssignment{}).WithObjects(assignments...).Build()

	parentCluster := mocks.NewCluster(t)
	parentCluster.EXPECT().GetClient().Return(parent).Maybe()
	mgr := mocks.NewManager(t)
	mgr.EXPECT().GetCluster(mock.Anything, multicluster.ClusterName("parent-cluster")).Return(parentCluster, nil).Maybe()
	return fixture{
		ctx:     mccontext.WithCluster(t.Context(), "parent-cluster"),
		account: account,
		parent:  parent,
		child:   child,
		sub: &authorizationintent.AuthorizationIntent{Manager: mgr, ClientFor: func(cluster string) (ctrlruntimeclient.Client, error) {
			require.Equal(t, "account-cluster", cluster)
			return child, nil
		}},
	}
}

func TestProcessGrantsCreatorOwnerInAccountWorkspace(t *testing.T) {
	f := newFixture(t, kcpcorev1alpha1.LogicalClusterPhaseReady, true)
	res, err := f.sub.Process(f.ctx, f.account)
	require.NoError(t, err)
	require.True(t, res.IsStopWithRequeue(), "Account must wait for the projection")

	var g pmauthorizationv1alpha1.RoleAssignment
	require.NoError(t, f.child.Get(f.ctx, ctrlruntimeclient.ObjectKey{Name: authorizationintent.CreatorAssignmentName}, &g))
	require.Equal(t, pmauthorizationv1alpha1.RoleAssignmentRoleOwner, g.Spec.RoleRef)
	require.Equal(t, pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: "creator@example.com"}, g.Spec.Subject)
	require.Empty(t, f.account.Annotations[authorizationintent.CreatedAnnotation])

	meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionTrue, Reason: "Reconciled", ObservedGeneration: g.Generation})
	g.Status.ObservedGeneration = g.Generation
	require.NoError(t, f.child.Status().Update(f.ctx, &g))
	res, err = f.sub.Process(f.ctx, f.account)
	require.NoError(t, err)
	require.True(t, res.IsContinue())
	require.Equal(t, "true", f.account.Annotations[authorizationintent.CreatedAnnotation])
}

func TestProcessDoesNotRestoreDeletedCreatorAssignment(t *testing.T) {
	f := newFixture(t, kcpcorev1alpha1.LogicalClusterPhaseReady, true)
	f.account.Annotations = map[string]string{authorizationintent.CreatedAnnotation: "true"}
	res, err := f.sub.Process(f.ctx, f.account)
	require.NoError(t, err)
	require.True(t, res.IsContinue())
	var g pmauthorizationv1alpha1.RoleAssignment
	require.True(t, apierrors.IsNotFound(f.child.Get(f.ctx, ctrlruntimeclient.ObjectKey{Name: authorizationintent.CreatorAssignmentName}, &g)), "creator access resurrected")
}

func TestProcessWaitsForAccountWorkspace(t *testing.T) {
	for _, test := range []struct {
		name          string
		phase         kcpcorev1alpha1.LogicalClusterPhaseType
		withWorkspace bool
	}{
		{name: "not created", withWorkspace: false},
		{name: "scheduling", phase: kcpcorev1alpha1.LogicalClusterPhaseScheduling, withWorkspace: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, test.phase, test.withWorkspace)
			res, err := f.sub.Process(f.ctx, f.account)
			require.NoError(t, err)
			require.True(t, res.IsStopWithRequeue())
		})
	}
}

func TestFinalizeRevokesEveryAssignmentInAccountWorkspace(t *testing.T) {
	assignment := func(name string) *pmauthorizationv1alpha1.RoleAssignment {
		return &pmauthorizationv1alpha1.RoleAssignment{ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}}}
	}
	// Cleanup must not depend on the workspace still being ready.
	f := newFixture(t, kcpcorev1alpha1.LogicalClusterPhaseUnavailable, true, assignment("creator"), assignment("member"))
	res, err := f.sub.Finalize(f.ctx, f.account)
	require.NoError(t, err)
	require.True(t, res.IsStopWithRequeue())
	var assignments pmauthorizationv1alpha1.RoleAssignmentList
	require.NoError(t, f.child.List(f.ctx, &assignments))
	require.Len(t, assignments.Items, 2)
	for i := range assignments.Items {
		require.False(t, assignments.Items[i].DeletionTimestamp.IsZero())
	}

	// The projector has removed the backend permissions and released the assignments.
	for i := range assignments.Items {
		assignments.Items[i].Finalizers = nil
		require.NoError(t, f.child.Update(f.ctx, &assignments.Items[i]))
	}
	res, err = f.sub.Finalize(f.ctx, f.account)
	require.NoError(t, err)
	require.True(t, res.IsContinue())
}

func TestFinalizeWithoutWorkspace(t *testing.T) {
	f := newFixture(t, "", false)
	f.account.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	res, err := f.sub.Finalize(f.ctx, f.account)
	require.NoError(t, err)
	require.True(t, res.IsContinue())
}
