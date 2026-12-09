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

package resource

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"
	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestResourceOwnership_PreventsSourceRecreationDuringTeardown(t *testing.T) {
	for _, tc := range []struct {
		name                                                                                   string
		deletingMesh, deletingResource, missingMesh, replacedMesh, lookupFailure, wantCreation bool
	}{
		{name: "active installation attributes source", wantCreation: true},
		{name: "deleting PlatformMesh prevents provisioning", deletingMesh: true},
		{name: "deleting Resource prevents provisioning", deletingResource: true},
		{name: "missing PlatformMesh prevents provisioning", missingMesh: true},
		{name: "recreated PlatformMesh cannot inherit old sources", replacedMesh: true},
		{name: "lookup failure is retried without provisioning", lookupFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
			scheme.AddKnownTypeWithName(ociRepoGvk, &unstructured.Unstructured{})
			scheme.AddKnownTypeWithName(ociRepoGvk.GroupVersion().WithKind(ociRepoGvk.Kind+"List"), &unstructured.UnstructuredList{})
			pm := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: "platform", UID: "mesh-uid", Finalizers: []string{"example.com/cleanup"}}}
			if tc.deletingMesh {
				now := metav1.Now()
				pm.DeletionTimestamp = &now
			}
			if tc.replacedMesh {
				pm.UID = "replacement-uid"
			}
			objects := []ctrlruntimeclient.Object{&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "mesh-profile", Namespace: pm.Namespace}, Data: map[string]string{"profile.yaml": "infra:\n  deploymentTechnology: fluxcd\ncomponents:\n  deploymentTechnology: fluxcd\n"}}}
			if !tc.missingMesh {
				objects = append(objects, pm)
			}
			runtimeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
					if _, ok := obj.(*pmcorev1alpha1.PlatformMesh); ok && tc.lookupFailure {
						return errors.New("runtime API unavailable")
					}
					return cl.Get(ctx, key, obj, opts...)
				},
			}).Build()
			writes := 0
			infraClient := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.PatchOption) error {
					writes++
					obj.SetUID("source-uid")
					return cl.Create(ctx, obj)
				},
			}).Build()
			sub := NewResourceSubroutine(infraClient, &config.OperatorConfig{Infra: config.InfraConfig{DeploymentTechnology: "fluxcd"}}, nil)
			sub.SetRuntimeClient(runtimeClient)
			resource := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "delivery.ocm.software/v1alpha1", "kind": "Resource",
				"metadata": map[string]any{"name": "portal-chart", "namespace": "platform"},
				"status":   map[string]any{"resource": map[string]any{"version": "1.2.3", "access": map[string]any{"imageReference": "oci://registry.example/portal:1.2.3"}}},
			}}
			resource.SetLabels(map[string]string{ownership.UIDLabel: "mesh-uid"})
			resource.SetAnnotations(map[string]string{ownership.NameAnnotation: pm.Name, ownership.NamespaceAnnotation: pm.Namespace, "artifact": "chart", "repo": "oci"})
			if tc.deletingResource {
				now := metav1.Now()
				resource.SetDeletionTimestamp(&now)
			}
			_, err := sub.Process(t.Context(), resource)
			if tc.lookupFailure {
				require.ErrorContains(t, err, "runtime API unavailable")
			} else {
				require.NoError(t, err)
			}
			source := &unstructured.Unstructured{}
			source.SetGroupVersionKind(ociRepoGvk)
			getErr := infraClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "portal", Namespace: pm.Namespace}, source)
			if tc.wantCreation {
				require.Equal(t, 1, writes)
				require.NoError(t, getErr)
				require.Equal(t, "mesh-uid", source.GetLabels()[ownership.UIDLabel])
				inv, err := ownership.Load(t.Context(), runtimeClient, pm)
				require.NoError(t, err)
				require.Len(t, inv.Entries, 1)
				require.Equal(t, "infra", inv.Entries[0].Target)
				require.Equal(t, "source-uid", string(inv.Entries[0].UID))
			} else {
				require.Zero(t, writes)
				require.True(t, apierrors.IsNotFound(getErr))
				require.True(t, apierrors.IsNotFound(runtimeClient.Get(t.Context(), ownership.Key(pm), &corev1.ConfigMap{})))
			}
		})
	}
}
