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

package ownership

import (
	"testing"

	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestOwnershipSafety_DeletedOwnedResourceCanBeRecreatedWithNewUID(t *testing.T) {
	for _, tc := range []struct{ name, target, workspace string }{
		{name: "runtime object", target: "runtime"},
		{name: "infra object", target: "infra"},
		{name: "KCP workspace object", target: "kcp", workspace: "root:providers:system"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := testMesh()
			raw := testClient(t)
			ctx := WithOwner(t.Context(), pm, raw)
			tracked := WrapClient(raw, tc.target, tc.workspace)
			original := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "generated", Namespace: pm.Namespace, UID: "original-uid"}, Data: map[string][]byte{"value": []byte("original")}}
			require.NoError(t, tracked.Create(ctx, original))
			inv, err := Load(ctx, raw, pm)
			require.NoError(t, err)
			require.Len(t, inv.Entries, 1)
			require.Equal(t, original.UID, inv.Entries[0].UID)
			require.NoError(t, raw.Delete(ctx, original))
			recreated := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: original.Name, Namespace: original.Namespace, UID: "recreated-uid"}, Data: map[string][]byte{"value": []byte("recreated")}}
			require.NoError(t, tracked.Create(ctx, recreated))
			require.Equal(t, string(pm.UID), recreated.Labels[UIDLabel])
			// A normal follow-up reconciliation must retain the recreated identity.
			before := recreated.DeepCopy()
			recreated.Data["value"] = []byte("updated")
			require.NoError(t, tracked.Patch(ctx, recreated, ctrlruntimeclient.MergeFrom(before)))
			inv, err = Load(ctx, raw, pm)
			require.NoError(t, err)
			require.Len(t, inv.Entries, 1)
			require.Equal(t, types.UID("recreated-uid"), inv.Entries[0].UID)
			require.Equal(t, tc.target, inv.Entries[0].Target)
			require.Equal(t, tc.workspace, inv.Entries[0].Workspace)
			require.Empty(t, inv.Preserved)
		})
	}
}

func TestOwnershipSafety_PreexistingExternalObjectStaysExternalAfterOperatorManagedFields(t *testing.T) {
	for _, tc := range []struct {
		name, manager string
		operatorLabel bool
	}{
		{name: "deployment field manager", manager: "platform-mesh-deployment"},
		{name: "KCP setup field manager", manager: "platform-mesh-kcp-setup"},
		{name: "bootstrap field manager", manager: "platform-mesh-operator"},
		{name: "source field manager", manager: "platform-mesh-resource"},
		{name: "later generic operator-created label", operatorLabel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := testMesh()
			external := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "supplied", Namespace: pm.Namespace, UID: "external-uid"}, Data: map[string][]byte{"credential": []byte("supplied")}}
			raw := testClient(t, external)
			tracked := WrapClient(raw, "runtime", "")
			ctx := WithOwner(t.Context(), pm, raw)
			before := external.DeepCopy()
			external.Annotations = map[string]string{"helm.sh/resource-policy": "keep"}
			require.NoError(t, tracked.Patch(ctx, external, ctrlruntimeclient.MergeFrom(before)))
			inv, err := Load(ctx, raw, pm)
			require.NoError(t, err)
			require.Empty(t, inv.Entries)
			require.Len(t, inv.Preserved, 1)
			// Server-side apply can later add an operator field manager to an
			// existing object. That does not change the original ownership decision.
			require.NoError(t, raw.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(external), external))
			if tc.manager != "" {
				external.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: tc.manager, Operation: metav1.ManagedFieldsOperationApply, APIVersion: "v1"}}
			}
			if tc.operatorLabel {
				external.Labels = map[string]string{"core.platform-mesh.io/operator-created": "true"}
			}
			require.NoError(t, raw.Update(ctx, external))
			before = external.DeepCopy()
			external.Annotations["argocd.argoproj.io/sync-options"] = "Prune=false"
			require.NoError(t, tracked.Patch(ctx, external, ctrlruntimeclient.MergeFrom(before)))
			inv, err = Load(ctx, raw, pm)
			require.NoError(t, err)
			require.Empty(t, inv.Entries)
			require.Len(t, inv.Preserved, 1)
			require.Equal(t, external.UID, inv.Preserved[0].UID)
			require.Empty(t, external.Labels[UIDLabel])
			require.Empty(t, external.OwnerReferences)
			require.Equal(t, []byte("supplied"), external.Data["credential"])
		})
	}
}
