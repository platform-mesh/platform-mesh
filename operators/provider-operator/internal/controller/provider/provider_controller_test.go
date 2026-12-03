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

package provider

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func newStoredProvider(t *testing.T, stored *pmprovidersv1alpha1.Provider) (ctrlruntimeclient.Client, *pmprovidersv1alpha1.Provider) {
	t.Helper()
	cl := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(stored).
		WithStatusSubresource(&pmprovidersv1alpha1.Provider{}).
		Build()
	old := &pmprovidersv1alpha1.Provider{}
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(stored), old))
	return cl, old
}

func TestCommitPatchesFinalizersAndStatus(t *testing.T) {
	ctx := context.Background()
	stored := newProvider()
	stored.Finalizers = nil
	cl, old := newStoredProvider(t, stored)

	provider := old.DeepCopy()
	provider.Finalizers = []string{finalizer}
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason, "waiting")
	provider.Status.ObservedGeneration = 3

	require.NoError(t, commit(ctx, cl, old, provider))

	got := &pmprovidersv1alpha1.Provider{}
	require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(provider), got))
	assert.Equal(t, []string{finalizer}, got.Finalizers)
	assert.Equal(t, int64(3), got.Status.ObservedGeneration)
	c := apimeta.FindStatusCondition(got.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	require.NotNil(t, c)
	assert.Equal(t, "waiting", c.Message)
}

func TestCommitRejectsStaleFinalizers(t *testing.T) {
	ctx := context.Background()
	cl, old := newStoredProvider(t, newProvider())

	// Someone else changes the Provider after it was read.
	other := old.DeepCopy()
	other.Finalizers = append(other.Finalizers, "other")
	require.NoError(t, cl.Update(ctx, other))

	provider := old.DeepCopy()
	provider.Finalizers = nil
	err := commit(ctx, cl, old, provider)
	assert.True(t, apierrors.IsConflict(err), "got %v", err)
}

func TestCommitSkipsStatusOfDeletedProvider(t *testing.T) {
	ctx := context.Background()
	stored := newProvider()
	stored.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	cl, old := newStoredProvider(t, stored)

	provider := old.DeepCopy()
	provider.Finalizers = nil
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason, "deleting")

	require.NoError(t, commit(ctx, cl, old, provider))
	err := cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(provider), &pmprovidersv1alpha1.Provider{})
	assert.True(t, apierrors.IsNotFound(err), "the Provider is gone once its last finalizer is removed")
}

func TestCommitWithoutChanges(t *testing.T) {
	cl, old := newStoredProvider(t, newProvider())
	assert.NoError(t, commit(context.Background(), cl, old, old.DeepCopy()))
}

func TestUpdateReadyCondition(t *testing.T) {
	provider := newProvider()
	updateReadyCondition(provider)
	ready := apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
	assert.Equal(t, "WorkspaceReady: not reconciled yet; KubeconfigReady: not reconciled yet", ready.Message)

	setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderReadyReason, "ws ready")
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigPendingReason, "waiting for CA")
	updateReadyCondition(provider)
	ready = apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
	assert.Equal(t, "KubeconfigReady: waiting for CA", ready.Message)

	setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderKubeconfigIssuedReason, "issued")
	updateReadyCondition(provider)
	ready = apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	assert.Equal(t, metav1.ConditionTrue, ready.Status)
	assert.Equal(t, pmprovidersv1alpha1.ProviderReadyReason, ready.Reason)
	assert.Equal(t, provider.Generation, provider.Status.ObservedGeneration)
}
