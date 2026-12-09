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

	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestCleanupSafety_RetainedChildrenWaitForOwningRelease(t *testing.T) {
	for _, tc := range []struct{ name, apiVersion, kind string }{
		{name: "Flux uninstall", apiVersion: "helm.toolkit.fluxcd.io/v2", kind: "HelmRelease"},
		{name: "Argo cascading deletion", apiVersion: "argoproj.io/v1alpha1", kind: "Application"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := cleanupTestMesh()
			release := cleanupTestObject(tc.apiVersion, tc.kind, "infra", "infra")
			release.SetFinalizers([]string{"example.com/uninstall"})
			retained := cleanupTestObject("postgresql.cnpg.io/v1", "Database", "platform", "retained-db")
			retained.SetAnnotations(map[string]string{"helm.sh/resource-policy": "keep"})
			s := cleanupTestScheme(t)
			runtimeClient := fake.NewClientBuilder().WithScheme(s).WithObjects(pm, retained).Build()
			infraClient := fake.NewClientBuilder().WithScheme(s).WithObjects(release).Build()
			parentEntry := cleanupTestEntry(release, "infra", "")
			childEntry := cleanupTestEntry(retained, "runtime", "")
			childEntry.Phase = "infra"
			childEntry.Parent = &parentEntry
			inv := &ownership.Inventory{Phase: "infra", Entries: []ownership.Entry{parentEntry, childEntry}}
			require.NoError(t, ownership.Save(t.Context(), runtimeClient, pm, inv))
			cleanup := NewCleanup(runtimeClient, infraClient, nil, "")
			pending, err := cleanup.deletePhase(t.Context(), pm, inv, "infra")
			require.NoError(t, err)
			require.True(t, pending)
			require.NoError(t, runtimeClient.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(retained), retained))
			require.True(t, retained.GetDeletionTimestamp().IsZero())
			require.NoError(t, infraClient.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(release), release))
			require.False(t, release.GetDeletionTimestamp().IsZero())
			// A retained child still waits if its own inventory entry is processed
			// in isolation after restart while the release's finalizer is pending.
			pending, err = cleanup.deletePhase(t.Context(), pm, &ownership.Inventory{Entries: []ownership.Entry{childEntry}}, "infra")
			require.NoError(t, err)
			require.True(t, pending)
			require.NoError(t, runtimeClient.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(retained), retained))
			require.True(t, retained.GetDeletionTimestamp().IsZero())
			release.SetFinalizers(nil)
			require.NoError(t, infraClient.Update(t.Context(), release))
			pending, err = NewCleanup(runtimeClient, infraClient, nil, "").deletePhase(t.Context(), pm, inv, "infra")
			require.NoError(t, err)
			require.True(t, pending)
			require.True(t, apierrors.IsNotFound(runtimeClient.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(retained), retained)))
		})
	}
}

func TestCleanupCapturesKCPGeneratedPKIAndPreservesSuppliedCA(t *testing.T) {
	pm := cleanupTestMesh()
	root := cleanupTestObject("operator.kcp.io/v1alpha1", "RootShard", pm.Namespace, "root")
	require.NoError(t, unstructured.SetNestedField(root.Object, "supplied-ca", "spec", "certificates", "caSecretRef", "name"))
	cert := cleanupTestObject("cert-manager.io/v1", "Certificate", pm.Namespace, "root-ca")
	require.NoError(t, unstructured.SetNestedField(cert.Object, "root-ca", "spec", "secretName"))
	require.NoError(t, unstructured.SetNestedStringMap(cert.Object, map[string]string{"operator.kcp.io/rootshard": "root"}, "spec", "secretTemplate", "labels"))
	generated := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "root-ca", Namespace: pm.Namespace, UID: "generated-ca", Labels: map[string]string{"operator.kcp.io/rootshard": "root"}, Annotations: map[string]string{"cert-manager.io/certificate-name": "root-ca"}}}
	supplied := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "supplied-ca", Namespace: pm.Namespace, UID: "supplied-ca", Labels: map[string]string{"operator.kcp.io/rootshard": "root"}}}
	cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, cert, generated, supplied).Build()
	require.NoError(t, NewCleanup(cl, nil, nil, "").captureArtifacts(t.Context(), pm, cleanupTestEntry(root, "runtime", ""), root))
	inv, err := ownership.Load(t.Context(), cl, pm)
	require.NoError(t, err)
	require.Len(t, inv.Entries, 2)
	for _, entry := range inv.Entries {
		require.NotEqual(t, "supplied-ca", entry.Name)
		require.Equal(t, "secrets", entry.Phase)
		if entry.Kind == "Secret" {
			require.Equal(t, "Certificate", entry.Parent.Kind)
		}
	}
}

func TestCleanupSafety_RejectsUnrecognizedDestinationsBeforeDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, apiVersion, kind, destinationName string
		flux                                    bool
	}{
		{name: "Argo unknown server", apiVersion: "argoproj.io/v1alpha1", kind: "Application"},
		{name: "Argo unknown named cluster", apiVersion: "argoproj.io/v1alpha1", kind: "Application", destinationName: "external-cluster"},
		{name: "Flux external kubeconfig", apiVersion: "helm.toolkit.fluxcd.io/v2", kind: "HelmRelease", flux: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := cleanupTestMesh()
			release := cleanupTestObject(tc.apiVersion, tc.kind, "infra", "infra")
			if tc.flux {
				require.NoError(t, unstructured.SetNestedMap(release.Object, map[string]any{"secretRef": map[string]any{"name": "external-config", "key": "kubeconfig"}}, "spec", "kubeConfig"))
			} else if tc.destinationName != "" {
				require.NoError(t, unstructured.SetNestedField(release.Object, tc.destinationName, "spec", "destination", "name"))
			} else {
				require.NoError(t, unstructured.SetNestedField(release.Object, "https://external.example", "spec", "destination", "server"))
			}
			configSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "external-config", Namespace: "infra"}, Data: map[string][]byte{"kubeconfig": []byte("apiVersion: v1\nkind: Config\ncurrent-context: external\ncontexts:\n- name: external\n  context: {cluster: external, user: external}\nclusters:\n- name: external\n  cluster: {server: 'https://external.example'}\nusers:\n- name: external\n  user: {token: test}\n")}}
			s := cleanupTestScheme(t)
			rawRuntime := fake.NewClientBuilder().WithScheme(s).WithObjects(pm).Build()
			rawInfra := fake.NewClientBuilder().WithScheme(s).WithObjects(release, configSecret).Build()
			discoveries, deletes := 0, 0
			callbacks := interceptor.Funcs{
				List: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
					discoveries++
					return cl.List(ctx, list, opts...)
				},
				Get: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
					if key.Name != configSecret.Name {
						discoveries++
					}
					return cl.Get(ctx, key, obj, opts...)
				},
				Delete: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.DeleteOption) error {
					deletes++
					return cl.Delete(ctx, obj, opts...)
				},
			}
			runtimeClient := interceptor.NewClient(rawRuntime, callbacks)
			infraClient := interceptor.NewClient(rawInfra, callbacks)
			err := NewCleanup(runtimeClient, infraClient, nil, "", "https://runtime.example", "https://infra.example").captureRelease(t.Context(), pm, cleanupTestEntry(release, "infra", ""), release)
			require.Error(t, err)
			require.Zero(t, discoveries)
			require.Zero(t, deletes)
			require.True(t, apierrors.IsNotFound(rawRuntime.Get(t.Context(), ownership.Key(pm), &corev1.ConfigMap{})))
			require.NoError(t, rawInfra.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(release), release))
			require.True(t, release.GetDeletionTimestamp().IsZero())
		})
	}
}
