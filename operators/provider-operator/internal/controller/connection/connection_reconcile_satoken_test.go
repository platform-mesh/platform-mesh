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
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// stubMinter returns a saTokenReconciler whose minter returns token and err,
// and records in *minted whether it was called.
func stubMinter(token string, err error, minted *bool) *saTokenReconciler {
	return &saTokenReconciler{
		mintTokenForServiceAccount: func(context.Context, ctrlruntimeclient.Client, *pmprovidersv1alpha1.Connection) (string, error) {
			if minted != nil {
				*minted = true
			}
			return token, err
		},
	}
}

func TestSATokenReconcilerGoesOnWithToken(t *testing.T) {
	fx := newFixture(t, "https://provider.example")

	res, err := stubMinter("stub-sa-token", nil, nil).reconcile(context.Background(), newFakeClient(t, fx.conn, fx.serviceAccount), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
}

func TestSATokenReconcilerWaitsForToken(t *testing.T) {
	fx := newFixture(t, "https://provider.example")

	res, err := stubMinter("", nil, nil).reconcile(context.Background(), newFakeClient(t, fx.conn, fx.serviceAccount), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true, requeueAfter: retrySATokenEmpty}, res)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionSATokenPendingReason)
}

func TestSATokenReconcilerFailsWhenMintingFails(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	boom := errors.New("boom")

	_, err := stubMinter("", boom, nil).reconcile(context.Background(), newFakeClient(t, fx.conn, fx.serviceAccount), fx.conn)

	assert.ErrorIs(t, err, boom)
}

func TestSATokenReconcilerWaitsForServiceAccount(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	minted := false

	res, err := stubMinter("stub-sa-token", nil, &minted).reconcile(context.Background(), newFakeClient(t, fx.conn), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true, requeueAfter: retryRejected}, res)
	assert.False(t, minted, "minted a token for a missing ServiceAccount")
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionServiceAccountNotFoundReason)
}

func TestSATokenReconcilerDoesNothingOnDeletion(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	fx.conn.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	minted := false

	res, err := stubMinter("stub-sa-token", nil, &minted).reconcile(context.Background(), nil, fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	assert.False(t, minted)
}

func TestDefaultSATokenMinterSecretPerConnectionOwnedByIt(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, "https://provider.example")
	cl := newFakeClient(t, fx.conn)

	// The SA-token controller has not populated the Secret yet.
	token, err := defaultSATokenMinter(ctx, cl, fx.conn)
	require.NoError(t, err)
	assert.Empty(t, token)

	secret := &corev1.Secret{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Name: saTokenSecretName(fx.conn), Namespace: fx.conn.Namespace}, secret))
	assert.Equal(t, fx.conn.Spec.ServiceAccountRef.Name, secret.Annotations[corev1.ServiceAccountNameKey])
	assert.Equal(t, []metav1.OwnerReference{{
		APIVersion: pmprovidersv1alpha1.SchemeGroupVersion.String(),
		Kind:       "Connection",
		Name:       fx.conn.Name,
		UID:        fx.conn.UID,
	}}, secret.OwnerReferences)

	secret.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte("sa-token")}
	require.NoError(t, cl.Update(ctx, secret))
	token, err = defaultSATokenMinter(ctx, cl, fx.conn)
	require.NoError(t, err)
	assert.Equal(t, "sa-token", token)

	other := fx.conn.DeepCopy()
	other.Name, other.UID = "other-connection", "other-connection-uid"
	assert.NotEqual(t, saTokenSecretName(fx.conn), saTokenSecretName(other), "two Connections share an SA-token Secret")
}
