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
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func testMesh() *pmcorev1alpha1.PlatformMesh {
	return &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: "platform", UID: "mesh-uid"}}
}

func testClient(t *testing.T, objects ...ctrlruntimeclient.Object) ctrlruntimeclient.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(append([]ctrlruntimeclient.Object{testMesh()}, objects...)...).Build()
}

func TestRecordsBeforeCreate(t *testing.T) {
	pm := testMesh()
	raw := testClient(t)
	cl := interceptor.NewClient(raw, interceptor.Funcs{
		Create: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
			if obj.GetName() == "new-secret" {
				inv, err := Load(ctx, raw, pm)
				require.NoError(t, err)
				require.Len(t, inv.Entries, 1)
				require.Empty(t, inv.Entries[0].UID)
				return fmt.Errorf("creation failed")
			}
			return cl.Create(ctx, obj, opts...)
		},
	})
	ctx := WithOwner(t.Context(), pm, cl)
	err := WrapClient(cl, "runtime", "").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "new-secret", Namespace: pm.Namespace}})
	require.ErrorContains(t, err, "creation failed")
	inv, err := Load(ctx, raw, pm)
	require.NoError(t, err)
	require.Equal(t, "new-secret", inv.Entries[0].Name)
}

func TestInventoryFailurePreventsCreation(t *testing.T) {
	pm := testMesh()
	raw := testClient(t)
	cl := interceptor.NewClient(raw, interceptor.Funcs{
		Create: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
			if obj.GetName() == Key(pm).Name {
				return fmt.Errorf("inventory unavailable")
			}
			t.Fatal("target must not be created without durable inventory")
			return nil
		},
	})
	err := WrapClient(cl, "runtime", "").Create(WithOwner(t.Context(), pm, cl), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: pm.Namespace}})
	require.ErrorContains(t, err, "inventory unavailable")
}

func TestOwnershipBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name     string
		labels   map[string]string
		tracked  bool
		rejected bool
	}{
		{name: "external"},
		{name: "legacy", labels: map[string]string{"core.platform-mesh.io/operator-created": "true", "other": "kept"}, tracked: true},
		{name: "owned", labels: map[string]string{UIDLabel: "mesh-uid", "other": "kept"}, tracked: true},
		{name: "foreign", labels: map[string]string{UIDLabel: "foreign-uid"}, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := testMesh()
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: pm.Namespace, UID: "secret-uid", Labels: tc.labels}}
			raw := testClient(t, secret)
			ctx := WithOwner(t.Context(), pm, raw)
			patch := ctrlruntimeclient.MergeFrom(secret.DeepCopy())
			secret.Data = map[string][]byte{"value": []byte("updated")}
			err := WrapClient(raw, "runtime", "").Patch(ctx, secret, patch)
			if tc.rejected {
				require.ErrorContains(t, err, "another PlatformMesh")
				return
			}
			require.NoError(t, err)
			inv, err := Load(ctx, raw, pm)
			require.NoError(t, err)
			if !tc.tracked {
				require.Empty(t, inv.Entries)
				require.Empty(t, secret.Labels[UIDLabel])
				require.Empty(t, secret.OwnerReferences)
				return
			}
			require.Len(t, inv.Entries, 1)
			require.Equal(t, secret.UID, inv.Entries[0].UID)
			require.Equal(t, "kept", secret.Labels["other"])
			require.Empty(t, secret.OwnerReferences)
		})
	}
}

func TestCrossClusterDoesNotSetOwnerReference(t *testing.T) {
	pm := testMesh()
	raw := testClient(t)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: pm.Namespace}}
	require.NoError(t, WrapClient(raw, "infra", "").Create(WithOwner(t.Context(), pm, raw), secret))
	require.Empty(t, secret.OwnerReferences)
	require.Equal(t, string(pm.UID), secret.Labels[UIDLabel])
}

func TestConcurrentInventoryRecords(t *testing.T) {
	pm := testMesh()
	cl := testClient(t)
	ctx := t.Context()
	errors := make(chan error, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			errors <- Record(ctx, cl, pm, Entry{Target: "kcp", Workspace: "root:workspace", APIVersion: "v1", Kind: "Secret", Name: fmt.Sprintf("secret-%d", i)})
		})
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	inv, err := Load(ctx, cl, pm)
	require.NoError(t, err)
	require.Len(t, inv.Entries, 8)
	stale := &Inventory{Entries: inv.Entries[:1], Phase: "services"}
	require.NoError(t, Save(ctx, cl, pm, stale))
	inv, err = Load(ctx, cl, pm)
	require.NoError(t, err)
	require.Len(t, inv.Entries, 8)
	require.Equal(t, "services", inv.Phase)
}

func TestInventoryRejectsUIDReplacement(t *testing.T) {
	pm := testMesh()
	cl := testClient(t)
	ctx := t.Context()
	entry := Entry{Target: "runtime", APIVersion: "v1", Kind: "Secret", Namespace: pm.Namespace, Name: "secret"}
	require.NoError(t, Record(ctx, cl, pm, entry))
	entry.UID = "first-uid"
	entry.Phase = "services"
	require.NoError(t, Record(ctx, cl, pm, entry))
	entry.Phase = ""
	require.NoError(t, Record(ctx, cl, pm, entry))
	inv, err := Load(ctx, cl, pm)
	require.NoError(t, err)
	require.Equal(t, "services", inv.Entries[0].Phase)
	entry.UID = "second-uid"
	require.ErrorContains(t, Record(ctx, cl, pm, entry), "changed UID")
	otherMesh := pm.DeepCopy()
	otherMesh.UID = "replacement-mesh"
	_, err = Load(ctx, cl, otherMesh)
	require.ErrorContains(t, err, "does not belong")
}

func TestInventoryUIDReplacementRequiresProducer(t *testing.T) {
	producer := &Entry{Target: "runtime", APIVersion: "helm.toolkit.fluxcd.io/v2", Kind: "HelmRelease", Name: "release", UID: "release-uid"}
	for name, tc := range map[string]struct {
		parent  *Entry
		wantErr bool
	}{
		"child recreated by its producer": {parent: producer},
		"entry without a producer":        {wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			pm := testMesh()
			cl := testClient(t)
			entry := Entry{Target: "runtime", APIVersion: "v1", Kind: "ServiceAccount", Name: "sa", UID: "old-uid", Parent: tc.parent}
			require.NoError(t, Record(t.Context(), cl, pm, entry))
			entry.UID = "new-uid"
			err := Record(t.Context(), cl, pm, entry)
			inv, loadErr := Load(t.Context(), cl, pm)
			require.NoError(t, loadErr)
			if tc.wantErr {
				require.ErrorContains(t, err, "changed UID")
				require.Equal(t, types.UID("old-uid"), inv.Entries[0].UID)
				return
			}
			require.NoError(t, err)
			require.Equal(t, types.UID("new-uid"), inv.Entries[0].UID)
		})
	}
}

func TestDeletingOwnerPreventsCreation(t *testing.T) {
	pm := testMesh()
	now := metav1.Now()
	pm.DeletionTimestamp = &now
	cl := testClient(t)
	err := WrapClient(cl, "runtime", "").Create(WithOwner(t.Context(), pm, cl), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: pm.Namespace}})
	require.ErrorContains(t, err, "deleting PlatformMesh")
	inv, err := Load(t.Context(), cl, pm)
	require.NoError(t, err)
	require.Empty(t, inv.Entries)
}

func TestApplyRecordsUnstructuredConfiguration(t *testing.T) {
	pm := testMesh()
	raw := testClient(t)
	cl := interceptor.NewClient(raw, interceptor.Funcs{
		Apply: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, config runtime.ApplyConfiguration, opts ...ctrlruntimeclient.ApplyOption) error {
			data, err := json.Marshal(config)
			require.NoError(t, err)
			obj := &unstructured.Unstructured{}
			require.NoError(t, json.Unmarshal(data, &obj.Object))
			require.Equal(t, string(pm.UID), obj.GetLabels()[UIDLabel])
			inv, err := Load(ctx, raw, pm)
			require.NoError(t, err)
			require.Len(t, inv.Entries, 1)
			obj.SetUID("applied-uid")
			return cl.Create(ctx, obj)
		},
	})
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "applied", "namespace": "other"}}}
	require.NoError(t, WrapClient(cl, "kcp", "root:orgs").Apply(WithOwner(t.Context(), pm, raw), ctrlruntimeclient.ApplyConfigurationFromUnstructured(obj)))
	inv, err := Load(t.Context(), raw, pm)
	require.NoError(t, err)
	require.Equal(t, "root:orgs", inv.Entries[0].Workspace)
	require.EqualValues(t, "applied-uid", inv.Entries[0].UID)
}

func TestRemovesForegroundOwnerReferences(t *testing.T) {
	pm := testMesh()
	ref := metav1.OwnerReference{APIVersion: pmcorev1alpha1.SchemeGroupVersion.String(), Kind: "PlatformMesh", Name: pm.Name, UID: pm.UID}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret", Namespace: pm.Namespace, UID: "secret-uid", Labels: map[string]string{UIDLabel: string(pm.UID)}, OwnerReferences: []metav1.OwnerReference{ref}}}
	raw := testClient(t, secret)
	ctx := WithOwner(t.Context(), pm, raw)
	patch := ctrlruntimeclient.MergeFrom(secret.DeepCopy())
	require.NoError(t, WrapClient(raw, "runtime", "").Patch(ctx, secret, patch))
	require.Empty(t, secret.OwnerReferences)
	cm := &corev1.ConfigMap{}
	require.NoError(t, raw.Get(ctx, Key(pm), cm))
	cm.OwnerReferences = []metav1.OwnerReference{ref}
	require.NoError(t, raw.Update(ctx, cm))
	inv, err := Load(ctx, raw, pm)
	require.NoError(t, err)
	require.NoError(t, Save(ctx, raw, pm, inv))
	require.NoError(t, raw.Get(ctx, Key(pm), cm))
	require.Empty(t, cm.OwnerReferences)
}
