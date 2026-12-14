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

package connection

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
)

func newStoredConnection(t *testing.T, stored *pmprovidersv1alpha1.Connection) (ctrlruntimeclient.Client, *pmprovidersv1alpha1.Connection) {
	t.Helper()
	cl := newFakeClient(t, stored)
	old := &pmprovidersv1alpha1.Connection{}
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(stored), old))
	return cl, old
}

func TestCommitPatchesFinalizersAndStatus(t *testing.T) {
	ctx := context.Background()
	cl, old := newStoredConnection(t, newFixture(t, "https://provider.example").conn)

	conn := old.DeepCopy()
	conn.Finalizers = []string{finalizer}
	setKubeconfigDelivered(conn, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionSATokenPendingReason, "waiting")
	conn.Status.ObservedGeneration = 3

	require.NoError(t, commit(ctx, cl, old, conn))

	got := &pmprovidersv1alpha1.Connection{}
	require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(conn), got))
	assert.Equal(t, []string{finalizer}, got.Finalizers)
	assert.Equal(t, int64(3), got.Status.ObservedGeneration)
	c := apimeta.FindStatusCondition(got.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
	require.NotNil(t, c)
	assert.Equal(t, "waiting", c.Message)
}

func TestCommitRejectsStaleFinalizers(t *testing.T) {
	ctx := context.Background()
	stored := newFixture(t, "https://provider.example").conn
	stored.Finalizers = []string{finalizer}
	cl, old := newStoredConnection(t, stored)

	// Someone else changes the Connection after it was read.
	other := old.DeepCopy()
	other.Finalizers = append(other.Finalizers, "other")
	require.NoError(t, cl.Update(ctx, other))

	conn := old.DeepCopy()
	conn.Finalizers = nil
	err := commit(ctx, cl, old, conn)
	assert.True(t, apierrors.IsConflict(err), "got %v", err)
}

func TestCommitSkipsStatusOfDeletedConnection(t *testing.T) {
	ctx := context.Background()
	stored := newFixture(t, "https://provider.example").conn
	stored.Finalizers = []string{finalizer}
	stored.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	cl, old := newStoredConnection(t, stored)

	conn := old.DeepCopy()
	conn.Finalizers = nil
	setKubeconfigDelivered(conn, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionServerUnreachableReason, "gone")

	require.NoError(t, commit(ctx, cl, old, conn))
	err := cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(conn), &pmprovidersv1alpha1.Connection{})
	assert.True(t, apierrors.IsNotFound(err), "the Connection is gone once its last finalizer is removed")
}

func TestCommitWithoutChanges(t *testing.T) {
	cl, old := newStoredConnection(t, newFixture(t, "https://provider.example").conn)
	assert.NoError(t, commit(context.Background(), cl, old, old.DeepCopy()))
}
