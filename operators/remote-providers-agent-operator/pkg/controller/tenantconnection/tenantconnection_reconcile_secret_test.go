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

package tenantconnection

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestSecretReconcilerGoesOnWithSecret(t *testing.T) {
	tenantConn := newTenantConnection()
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Hour)))
	cl := newFakeClient(t, tenantConn, secret)

	res, err := (&secretReconciler{client: cl}).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), &corev1.Secret{}))
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(tenantConn), &remotev1alpha1.TenantConnection{}))
}

func TestSecretReconcilerStopsWhileSecretIsDeleted(t *testing.T) {
	tenantConn := newTenantConnection()
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Hour)))
	markDeleted(secret)

	res, err := (&secretReconciler{client: newFakeClient(t, tenantConn)}).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true}, res)
}

func TestSecretReconcilerDeletesTenantConnectionWithoutSecret(t *testing.T) {
	tenantConn := newTenantConnection()
	cl := newFakeClient(t, tenantConn)

	res, err := (&secretReconciler{client: cl}).reconcile(context.Background(), tenantConn, nil)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true}, res)
	got := &remotev1alpha1.TenantConnection{}
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(tenantConn), got))
	assert.False(t, got.DeletionTimestamp.IsZero(), "the TenantConnection is being deleted, held by its finalizer")
}

func TestSecretReconcilerDeletesSecretOnDeletion(t *testing.T) {
	tenantConn := newTenantConnection()
	markDeleted(tenantConn)
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Hour)))
	cl := newFakeClient(t, secret)

	res, err := (&secretReconciler{client: cl}).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	err = cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), &corev1.Secret{})
	assert.True(t, apierrors.IsNotFound(err), "the kubeconfig Secret is deleted, got %v", err)
}

func TestSecretReconcilerGoesOnOnDeletionWithoutSecret(t *testing.T) {
	tenantConn := newTenantConnection()
	markDeleted(tenantConn)

	res, err := (&secretReconciler{client: newFakeClient(t)}).reconcile(context.Background(), tenantConn, nil)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
}
