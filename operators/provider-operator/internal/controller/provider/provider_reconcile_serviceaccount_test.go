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
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// newServiceAccountReconciler returns a serviceAccountReconciler whose provider
// workspace is workspace.
func newServiceAccountReconciler(workspace ctrlruntimeclient.Client) *serviceAccountReconciler {
	return &serviceAccountReconciler{
		kcpAdminClient:  fakeKCP{testWorkspacePath: workspace},
		providersWsPath: DefaultProvidersWorkspace,
	}
}

func TestServiceAccountReconcilerEnsuresServiceAccount(t *testing.T) {
	workspace := newFakeClient(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: testProvider + "-provider-token", Namespace: providerSANamespace},
	})
	provider := newProvider()

	res, err := newServiceAccountReconciler(workspace).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	ctx := context.Background()
	require.NoError(t, workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Name: providerSANamespace}, &corev1.Namespace{}))
	require.NoError(t, workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: providerSANamespace, Name: testProvider + "-provider"}, &corev1.ServiceAccount{}))
	crb := &rbacv1.ClusterRoleBinding{}
	require.NoError(t, workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Name: testProvider + "-provider"}, crb))
	assert.Equal(t, "cluster-admin", crb.RoleRef.Name)
	assert.Equal(t, []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: providerSANamespace, Name: testProvider + "-provider"}}, crb.Subjects)
	err = workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: providerSANamespace, Name: testProvider + "-provider-token"}, &corev1.Secret{})
	assert.True(t, apierrors.IsNotFound(err), "the legacy token Secret is deleted, got %v", err)
	assert.Nil(t, apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionKubeconfigReady), "the kubeconfig reconciler sets KubeconfigReady")
}

func TestServiceAccountReconcilerFixesClusterRoleBinding(t *testing.T) {
	workspace := newFakeClient(t, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: testProvider + "-provider"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.UserKind, Name: "someone"}},
	})

	_, err := newServiceAccountReconciler(workspace).reconcile(testContext(), nil, newProvider())
	require.NoError(t, err)

	crb := &rbacv1.ClusterRoleBinding{}
	require.NoError(t, workspace.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testProvider + "-provider"}, crb))
	assert.Equal(t, []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: providerSANamespace, Name: testProvider + "-provider"}}, crb.Subjects)
}

func TestServiceAccountReconcilerFails(t *testing.T) {
	workspace := fake.NewClientBuilder().WithScheme(testScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
			return errors.New("boom")
		},
	}).Build()
	provider := newProvider()

	_, err := newServiceAccountReconciler(workspace).reconcile(testContext(), nil, provider)

	assert.ErrorContains(t, err, "boom")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigFailedReason)
}

func TestServiceAccountReconcilerDoesNothingOnDeletion(t *testing.T) {
	provider := newProvider()
	provider.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	// No fake clients: any call into kcp panics.
	r := &serviceAccountReconciler{kcpAdminClient: fakeKCP{}, providersWsPath: DefaultProvidersWorkspace}

	res, err := r.reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
}
