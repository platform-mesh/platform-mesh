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

package subroutines

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestProvidersecretFinalize_DeletesManagedProvidersBeforeTheKubeconfigSecrets(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	require.NoError(t, pmprovidersv1alpha1.AddToScheme(scheme))

	const ns = "platform-mesh-system"
	mesh := &pmcorev1alpha1.PlatformMesh{
		ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: ns},
		Spec: pmcorev1alpha1.PlatformMeshSpec{Kcp: pmcorev1alpha1.Kcp{ProviderConnections: []pmcorev1alpha1.ProviderConnection{
			{Path: "root:providers:a", Secret: "scoped-kubeconfig", AdminAuth: ptr.To(false)},
			{Path: "root:platform-mesh-system", Secret: "admin-kubeconfig", AdminAuth: ptr.To(true)},
		}}},
	}
	provider := func(name, mesh string) *pmprovidersv1alpha1.ManagedProvider {
		p := &pmprovidersv1alpha1.ManagedProvider{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Finalizers: []string{"provider/cleanup"}}}
		p.Spec.PlatformMeshReference.Name = mesh
		return p
	}
	secret := func(name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		mesh, provider("mine", "mesh"), provider("theirs", "other-mesh"),
		secret("scoped-kubeconfig"), secret("admin-kubeconfig"), secret("unrelated"),
	).Build()
	sub := NewProviderSecretSubroutine(cl, nil, nil, "")
	ctx := context.WithValue(context.Background(), keys.ConfigCtxKey, config.OperatorConfig{KCP: config.KCPConfig{Namespace: ns}})

	exists := func(obj ctrlruntimeclient.Object) bool {
		return !apierrors.IsNotFound(cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), obj))
	}

	// The provider cleans up after itself first: its kubeconfig has to stay until it is gone.
	result, err := sub.Finalize(ctx, mesh)
	require.NoError(t, err)
	require.True(t, result.IsStopWithRequeue())
	mine := provider("mine", "mesh")
	require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(mine), mine))
	require.False(t, mine.DeletionTimestamp.IsZero())
	require.True(t, exists(secret("scoped-kubeconfig")))
	require.True(t, exists(secret("admin-kubeconfig")))

	mine.Finalizers = nil
	require.NoError(t, cl.Update(ctx, mine))
	result, err = sub.Finalize(ctx, mesh)
	require.NoError(t, err)
	require.True(t, result.IsContinue())
	require.False(t, exists(secret("scoped-kubeconfig")))
	require.False(t, exists(secret("admin-kubeconfig")))
	require.True(t, exists(secret("unrelated")), "only the secrets of the provider connections go")
	require.True(t, exists(provider("theirs", "other-mesh")), "providers of other meshes are not touched")
}
