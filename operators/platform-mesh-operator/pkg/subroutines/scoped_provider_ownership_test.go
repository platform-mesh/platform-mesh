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
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestScopedProviderOwnershipInventory(t *testing.T) {
	for _, existingNamespace := range []bool{false, true} {
		name := "generated namespace"
		if existingNamespace {
			name = "existing namespace"
		}
		t.Run(name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			require.NoError(t, rbacv1.AddToScheme(scheme))
			require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
			pm := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{
				Name: "platform-mesh", Namespace: "platform-mesh-system", UID: "mesh-uid",
			}}
			runtimeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pm).Build()
			ctx := ownership.WithOwner(t.Context(), pm, runtimeClient)
			paths := []string{"root:providers:one", "root:providers:two"}
			for _, workspacePath := range paths {
				builder := fake.NewClientBuilder().WithScheme(scheme)
				if existingNamespace {
					builder.WithObjects(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: defaultScopedSANamespace}})
				}
				kcpClient := builder.Build()
				helper := mocks.NewKcpHelper(t)
				cfg := &rest.Config{}
				helper.EXPECT().NewKcpClient(cfg, workspacePath).Return(kcpClient, nil)
				ownedClient, err := newOwnedKcpClient(helper, cfg, workspacePath)
				require.NoError(t, err)
				saName, err := ensureScopedProviderServiceAccountAndRBAC(ctx, ownedClient, "provider", []ScopedRBACSpec{{
					Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}}},
				}})
				require.NoError(t, err)
				sa := &corev1.ServiceAccount{}
				require.NoError(t, kcpClient.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: defaultScopedSANamespace, Name: saName}, sa))
				require.Equal(t, string(pm.UID), sa.Labels[ownership.UIDLabel])
			}
			// Removing a connection from the spec must not lose its cleanup targets.
			pm.Spec.Kcp.ProviderConnections = nil
			inv, err := ownership.Load(ctx, runtimeClient, pm)
			require.NoError(t, err)
			wantPerPath := 5
			if existingNamespace {
				wantPerPath--
			}
			require.Len(t, inv.Entries, wantPerPath*len(paths))
			counts := make(map[string]int)
			for _, entry := range inv.Entries {
				require.Equal(t, "kcp", entry.Target)
				counts[entry.Workspace]++
				if existingNamespace {
					require.NotEqual(t, "Namespace", entry.Kind)
				}
			}
			for _, workspacePath := range paths {
				require.Equal(t, wantPerPath, counts[workspacePath])
			}
		})
	}
}
