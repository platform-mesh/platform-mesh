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
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/authorizationintent"
	"go.platform-mesh.io/account-operator/pkg/subroutines/mocks"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestIntentDoesNotRestoreRevokedCreatorGrant(t *testing.T) {
	ctx := t.Context()
	s := runtime.NewScheme()
	_ = pmcorev1alpha1.AddToScheme(s)
	creator := "creator"
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "a", UID: "account"}, Spec: pmcorev1alpha1.AccountSpec{Creator: &creator}}
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&pmcorev1alpha1.AuthorizationGrant{}).WithObjects(account).Build()
	cluster := mocks.NewCluster(t)
	cluster.EXPECT().GetClient().Return(c)
	mgr := mocks.NewManager(t)
	mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
	sub := &authorizationintent.AuthorizationIntent{Manager: mgr}
	if _, err := sub.Process(ctx, account); err != nil {
		t.Fatal(err)
	}
	var g pmcorev1alpha1.AuthorizationGrant
	if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "bootstrap-account"}, &g); err != nil {
		t.Fatal(err)
	}
	g.Spec.State = "Revoked"
	g.Generation = 1
	if err := c.Update(ctx, &g); err != nil {
		t.Fatal(err)
	}
	meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionTrue, Reason: "Reconciled", ObservedGeneration: 1})
	g.Status.ObservedGeneration = 1
	if err := c.Status().Update(ctx, &g); err != nil {
		t.Fatal(err)
	}
	// A fresh core instance sees the retained intent rather than restoring access.
	sub = &authorizationintent.AuthorizationIntent{Manager: mgr}
	if _, err := sub.Process(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: g.Name}, &g); err != nil {
		t.Fatal(err)
	}
	if g.Spec.State != "Revoked" {
		t.Fatal("creator access resurrected")
	}
	if account.Annotations["authz.platform-mesh.io/bootstrap-created"] != "true" {
		t.Fatal("initialization did not settle revoked desired state")
	}
}

func TestFinalizeWaitsForCleanupOfThisAccountUID(t *testing.T) {
	ctx := t.Context()
	scheme := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "example", UID: "current"}}
	grant := &pmcorev1alpha1.AuthorizationGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "reader", UID: "grant", Finalizers: []string{pmcorev1alpha1.AuthorizationGrantFinalizer}},
		Spec: pmcorev1alpha1.AuthorizationGrantSpec{
			AccountRef: pmcorev1alpha1.GrantAccountReference{Name: account.Name, UID: "current"},
			State:      "Active",
		},
	}
	previous := grant.DeepCopy()
	previous.Name = "previous-reader"
	previous.Spec.AccountRef.UID = "previous"
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(grant).WithObjects(grant, previous).Build()
	cluster := mocks.NewCluster(t)
	cluster.EXPECT().GetClient().Return(c)
	mgr := mocks.NewManager(t)
	mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
	sub := &authorizationintent.AuthorizationIntent{Manager: mgr}

	res, err := sub.Finalize(ctx, account)
	require.NoError(t, err)
	require.True(t, res.IsStopWithRequeue())
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(grant), grant))
	require.False(t, grant.DeletionTimestamp.IsZero())
	res, err = sub.Finalize(ctx, account)
	require.NoError(t, err)
	require.True(t, res.IsStopWithRequeue())

	// The projector has removed the backend permissions and released this grant.
	grant.Finalizers = nil
	require.NoError(t, c.Update(ctx, grant))
	res, err = sub.Finalize(ctx, account)
	require.NoError(t, err)
	require.True(t, res.IsContinue())
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(previous), previous))
	require.Equal(t, "Active", previous.Spec.State)
}
