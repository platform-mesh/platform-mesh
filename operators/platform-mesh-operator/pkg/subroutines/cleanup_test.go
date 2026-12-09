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
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"
	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func cleanupTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(s))
	require.NoError(t, appsv1.AddToScheme(s))
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, pmprovidersv1alpha1.AddToScheme(s))
	for _, gvk := range []schema.GroupVersionKind{
		{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"},
		{Group: "cert-manager.io", Version: "v1", Kind: "Issuer"},
		{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"},
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application"},
		{Group: "delivery.ocm.software", Version: "v1alpha1", Kind: "Resource"},
		{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "OCIRepository"},
		{Group: "tenancy.kcp.io", Version: "v1alpha1", Kind: "Workspace"},
		{Group: "apis.kcp.io", Version: "v1alpha1", Kind: "APIBinding"},
		{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Cluster"},
		{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Database"},
	} {
		s.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		s.AddKnownTypeWithName(gvk.GroupVersion().WithKind(gvk.Kind+"List"), &unstructured.UnstructuredList{})
	}
	return s
}

func cleanupTestMesh() *pmcorev1alpha1.PlatformMesh {
	return &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: "platform", UID: "mesh-uid", Finalizers: []string{ProvidersecretSubroutineFinalizer}}}
}

func cleanupTestObject(apiVersion, kind, namespace, name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(apiVersion)
	obj.SetKind(kind)
	obj.SetNamespace(namespace)
	obj.SetName(name)
	obj.SetUID(types.UID(name + "-uid"))
	return obj
}

func cleanupTestEntry(obj *unstructured.Unstructured, target, workspace string) ownership.Entry {
	return ownership.Entry{APIVersion: obj.GetAPIVersion(), Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName(), UID: obj.GetUID(), Target: target, Workspace: workspace}
}

func TestCleanupBatch_DeletesDependentsBeforeDependencies(t *testing.T) {
	for _, tc := range []struct {
		name         string
		kind         string
		dependencies bool
		waves        []string
		want         []string
	}{
		{name: "Flux dependsOn across namespaces", kind: "HelmRelease", dependencies: true, want: []string{"portal"}},
		{name: "Argo highest sync wave first", kind: "Application", waves: []string{"-1", "3", "3"}, want: []string{"iam", "portal"}},
		{name: "independent releases share a batch", kind: "HelmRelease", want: []string{"gateway", "iam", "portal"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := make([]ownership.Entry, 0, 3)
			live := map[string]*unstructured.Unstructured{}
			for i, name := range []string{"gateway", "iam", "portal"} {
				obj := cleanupTestObject("helm.toolkit.fluxcd.io/v2", tc.kind, "infra", name)
				if tc.kind == "Application" {
					obj.SetAPIVersion("argoproj.io/v1alpha1")
				}
				if tc.dependencies && i > 0 {
					require.NoError(t, unstructured.SetNestedSlice(obj.Object, []any{map[string]any{"name": []string{"gateway", "iam"}[i-1], "namespace": "infra"}}, "spec", "dependsOn"))
				}
				if tc.waves != nil {
					obj.SetAnnotations(map[string]string{"argocd.argoproj.io/sync-wave": tc.waves[i]})
				}
				e := cleanupTestEntry(obj, "infra", "")
				entries = append(entries, e)
				live[entryKey(e)] = obj
			}
			names := make([]string, 0, len(entries))
			for _, e := range cleanupBatch(entries, live, "services") {
				names = append(names, e.Name)
			}
			require.ElementsMatch(t, tc.want, names)
		})
	}
}

func TestCleanupBatch_KeepsWorkspaceExportsUntilConsumersAreGone(t *testing.T) {
	entries := []ownership.Entry{
		{Target: "kcp", Workspace: "root", Kind: "Workspace", Name: "platform-mesh-system"},
		{Target: "kcp", Workspace: "root", Kind: "Workspace", Name: "providers"},
		{Target: "kcp", Workspace: "root", Kind: "Workspace", Name: "orgs"},
	}
	for _, name := range []string{"orgs", "providers", "platform-mesh-system"} {
		selected := cleanupBatch(entries, nil, "kcp")
		require.Len(t, selected, 1)
		require.Equal(t, name, selected[0].Name)
		entries = slices.DeleteFunc(entries, func(e ownership.Entry) bool { return e.Name == name })
	}
}

func TestCleanup_DeletePhaseWaitsForFinalizersAndRetriesErrors(t *testing.T) {
	for _, tc := range []struct {
		name        string
		deleteError bool
	}{
		{name: "child finalizer blocks dependent batch"}, {name: "delete failure keeps inventory for retry", deleteError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := cleanupTestMesh()
			gateway := cleanupTestObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "infra", "gateway")
			portal := cleanupTestObject(gateway.GetAPIVersion(), gateway.GetKind(), gateway.GetNamespace(), "portal")
			portal.SetFinalizers([]string{"example.com/cleanup"})
			require.NoError(t, unstructured.SetNestedSlice(portal.Object, []any{map[string]any{"name": "gateway"}}, "spec", "dependsOn"))
			failDelete := tc.deleteError
			deletes := 0
			cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, gateway, portal).WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.DeleteOption) error {
					deletes++
					if failDelete {
						return errors.New("API unavailable")
					}
					return cl.Delete(ctx, obj, opts...)
				},
			}).Build()
			inv := &ownership.Inventory{Entries: []ownership.Entry{cleanupTestEntry(gateway, "infra", ""), cleanupTestEntry(portal, "infra", "")}, Phase: "services"}
			require.NoError(t, ownership.Save(t.Context(), cl, pm, inv))
			sub := NewCleanup(cl, cl, nil, "")
			pending, err := sub.deletePhase(t.Context(), pm, inv, "services")
			if tc.deleteError {
				require.ErrorContains(t, err, "API unavailable")
				failDelete = false
				pending, err = sub.deletePhase(t.Context(), pm, inv, "services")
			}
			require.NoError(t, err)
			require.True(t, pending)
			require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(gateway), gateway))
			require.True(t, gateway.GetDeletionTimestamp().IsZero())
			require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(portal), portal))
			require.False(t, portal.GetDeletionTimestamp().IsZero())
			before := deletes
			pending, err = sub.deletePhase(t.Context(), pm, inv, "services")
			require.NoError(t, err)
			require.True(t, pending)
			require.Equal(t, before, deletes)
			portal.SetFinalizers(nil)
			require.NoError(t, cl.Update(t.Context(), portal))
			pending, err = sub.deletePhase(t.Context(), pm, inv, "services")
			require.NoError(t, err)
			require.True(t, pending)
			require.True(t, apierrors.IsNotFound(cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(gateway), gateway)))
			saved, err := ownership.Load(t.Context(), cl, pm)
			require.NoError(t, err)
			require.Equal(t, []ownership.Entry{inv.Entries[0]}, saved.Entries)
			require.Equal(t, "services", saved.Phase)
		})
	}
}

func TestCleanup_DeletePhaseRefusesReplacedUID(t *testing.T) {
	pm := cleanupTestMesh()
	source := cleanupTestObject("source.toolkit.fluxcd.io/v1", "OCIRepository", "infra", "portal")
	entry := cleanupTestEntry(source, "infra", "")
	source.SetUID("replacement-uid")
	cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, source).Build()
	pending, err := NewCleanup(cl, cl, nil, "").deletePhase(t.Context(), pm, &ownership.Inventory{Entries: []ownership.Entry{entry}}, "sources")
	require.ErrorContains(t, err, "changed UID")
	require.False(t, pending)
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(source), source))
	require.True(t, source.GetDeletionTimestamp().IsZero())
}

func TestCleanup_DeletePhaseKeepsCRDProviderUntilInstancesAreGone(t *testing.T) {
	pm := cleanupTestMesh()
	newRelease := func(name string) *unstructured.Unstructured {
		return cleanupTestObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "infra", name)
	}
	provider, consumer := newRelease("gateway"), newRelease("marketplace")
	crd := cleanupTestObject("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "clusteraccesses.gateway.example.io")
	instance := cleanupTestObject("gateway.example.io/v1", "ClusterAccess", "infra", "marketplace")
	instance.SetFinalizers([]string{"gateway.example.io/schema-cleanup"})
	child := func(obj *unstructured.Unstructured, parent *unstructured.Unstructured) ownership.Entry {
		p := cleanupTestEntry(parent, "infra", "")
		e := cleanupTestEntry(obj, "infra", "")
		e.Parent = &p
		return e
	}
	crdEntry, instanceEntry := child(crd, provider), child(instance, consumer)
	cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, provider, consumer, crd, instance).Build()
	sub := NewCleanup(cl, cl, nil, "")
	exists := func(obj *unstructured.Unstructured) bool {
		err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(obj), obj.DeepCopy())
		return err == nil
	}
	inv := &ownership.Inventory{Entries: []ownership.Entry{cleanupTestEntry(provider, "infra", ""), cleanupTestEntry(consumer, "infra", ""), crdEntry, instanceEntry}}
	for i := range inv.Entries {
		inv.Entries[i].Phase = "services"
	}

	pending, err := sub.deletePhase(t.Context(), pm, inv, "services")
	require.NoError(t, err)
	require.True(t, pending)
	require.False(t, exists(consumer))
	require.True(t, exists(provider))

	// The instance is stuck on a finalizer only the provider's controller can run.
	inv.Entries = []ownership.Entry{inv.Entries[0], inv.Entries[2], inv.Entries[3]}
	pending, err = sub.deletePhase(t.Context(), pm, inv, "services")
	require.NoError(t, err)
	require.True(t, pending)
	require.True(t, exists(provider))
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(instance), instance))
	require.False(t, instance.GetDeletionTimestamp().IsZero())

	instance.SetFinalizers(nil)
	require.NoError(t, cl.Update(t.Context(), instance))
	inv.Entries = inv.Entries[:2]
	pending, err = sub.deletePhase(t.Context(), pm, inv, "services")
	require.NoError(t, err)
	require.True(t, pending)
	require.False(t, exists(provider))
}

func TestCleanup_DeletePhaseRejectsDependencyCycles(t *testing.T) {
	pm := cleanupTestMesh()
	one := cleanupTestObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "infra", "one")
	two := cleanupTestObject(one.GetAPIVersion(), one.GetKind(), one.GetNamespace(), "two")
	require.NoError(t, unstructured.SetNestedSlice(one.Object, []any{map[string]any{"name": "two"}}, "spec", "dependsOn"))
	require.NoError(t, unstructured.SetNestedSlice(two.Object, []any{map[string]any{"name": "one"}}, "spec", "dependsOn"))
	cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, one, two).Build()
	pending, err := NewCleanup(cl, cl, nil, "").deletePhase(t.Context(), pm, &ownership.Inventory{Entries: []ownership.Entry{cleanupTestEntry(one, "infra", ""), cleanupTestEntry(two, "infra", "")}}, "services")
	require.ErrorContains(t, err, "cyclic")
	require.False(t, pending)
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(one), one))
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(two), two))
}

func TestCleanup_DeletePhaseRequiresOwnershipBeforeCompletingPendingEntry(t *testing.T) {
	for _, verified := range []bool{false, true} {
		t.Run(map[bool]string{false: "unrelated resource survives failed creation", true: "owned resource recovers after incomplete inventory write"}[verified], func(t *testing.T) {
			pm := cleanupTestMesh()
			obj := cleanupTestObject("source.toolkit.fluxcd.io/v1", "OCIRepository", "infra", "portal")
			if verified {
				obj.SetLabels(map[string]string{ownership.UIDLabel: string(pm.UID)})
			}
			entry := cleanupTestEntry(obj, "infra", "")
			entry.UID = ""
			cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, obj).Build()
			require.NoError(t, ownership.Record(t.Context(), cl, pm, entry))
			pending, err := NewCleanup(cl, cl, nil, "").deletePhase(t.Context(), pm, &ownership.Inventory{Entries: []ownership.Entry{entry}}, "sources")
			if !verified {
				require.ErrorContains(t, err, "cannot verify ownership")
				require.False(t, pending)
				require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(obj), obj))
				return
			}
			require.NoError(t, err)
			require.True(t, pending)
			require.True(t, apierrors.IsNotFound(cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(obj), obj)))
			inv, err := ownership.Load(t.Context(), cl, pm)
			require.NoError(t, err)
			require.Equal(t, obj.GetUID(), inv.Entries[0].UID)
		})
	}
}

func TestCleanup_ManagedProviderCascadePreservesOtherMeshes(t *testing.T) {
	pm := cleanupTestMesh()
	referencing := &pmprovidersv1alpha1.ManagedProvider{ObjectMeta: metav1.ObjectMeta{Name: "provider", Namespace: pm.Namespace, UID: "provider-uid", Finalizers: []string{"example.com/cleanup"}}, Spec: pmprovidersv1alpha1.ManagedProviderSpec{PlatformMeshReference: pmprovidersv1alpha1.PlatformMeshReferenceSpec{Name: pm.Name}}}
	unrelated := referencing.DeepCopy()
	unrelated.Name = "other-provider"
	unrelated.UID = "other-uid"
	unrelated.Spec.PlatformMeshReference.Name = "other-mesh"
	cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, referencing, unrelated).Build()
	sub := NewCleanup(cl, nil, nil, "")
	pending, err := sub.deleteProviders(t.Context(), pm)
	require.NoError(t, err)
	require.True(t, pending)
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(referencing), referencing))
	require.False(t, referencing.DeletionTimestamp.IsZero())
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(unrelated), unrelated))
	require.True(t, unrelated.DeletionTimestamp.IsZero())
	referencing.Finalizers = nil
	require.NoError(t, cl.Update(t.Context(), referencing))
	pending, err = sub.deleteProviders(t.Context(), pm)
	require.NoError(t, err)
	require.False(t, pending)
}

type cleanupWorkspaceClients map[string]ctrlruntimeclient.Client

func (h cleanupWorkspaceClients) NewKcpClient(_ *rest.Config, path string) (ctrlruntimeclient.Client, error) {
	cl, ok := h[path]
	if !ok {
		return nil, errors.New("workspace unreachable")
	}
	return cl, nil
}

func TestCleanup_KCPDeletesDeepestWorkspaceAndPreservesBindings(t *testing.T) {
	pm := cleanupTestMesh()
	parent := cleanupTestObject("tenancy.kcp.io/v1alpha1", "Workspace", "", "orgs")
	child := cleanupTestObject(parent.GetAPIVersion(), parent.GetKind(), "", "tenant")
	binding := cleanupTestObject("apis.kcp.io/v1alpha1", "APIBinding", "", "core")
	s := cleanupTestScheme(t)
	root := fake.NewClientBuilder().WithScheme(s).WithObjects(parent).Build()
	orgs := fake.NewClientBuilder().WithScheme(s).WithObjects(child, binding).Build()
	cfg := config.NewOperatorConfig()
	cfg.KCP.Namespace = pm.Namespace
	cfg.KCP.ClusterAdminSecretName = "admin"
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "admin", Namespace: pm.Namespace}, Data: map[string][]byte{"kubeconfig": []byte("apiVersion: v1\nkind: Config\ncurrent-context: admin\ncontexts:\n- name: admin\n  context: {cluster: kcp, user: admin}\nclusters:\n- name: kcp\n  cluster: {server: 'https://kcp.example'}\nusers:\n- name: admin\n  user: {token: test}\n")}}
	runtimeClient := fake.NewClientBuilder().WithScheme(s).WithObjects(pm, secret).Build()
	ctx := pmconfig.SetConfigInContext(t.Context(), cfg)
	inv := &ownership.Inventory{Entries: []ownership.Entry{cleanupTestEntry(parent, "kcp", "root"), cleanupTestEntry(child, "kcp", "root:orgs"), cleanupTestEntry(binding, "kcp", "root:orgs")}}
	sub := NewCleanup(runtimeClient, nil, cleanupWorkspaceClients{"root": root, "root:orgs": orgs}, "https://kcp.example")
	pending, err := sub.deletePhase(ctx, pm, inv, "kcp")
	require.NoError(t, err)
	require.True(t, pending)
	require.True(t, apierrors.IsNotFound(orgs.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(child), child)))
	require.NoError(t, root.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(parent), parent))
	require.NoError(t, orgs.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding))
	require.True(t, binding.GetDeletionTimestamp().IsZero())
	pending, err = sub.deletePhase(ctx, pm, inv, "kcp")
	require.NoError(t, err)
	require.True(t, pending)
	require.True(t, apierrors.IsNotFound(root.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(parent), parent)))
}

func TestCleanup_FinalizeResumesPhaseAndPreservesExternalInputs(t *testing.T) {
	pm := cleanupTestMesh()
	source := cleanupTestObject("source.toolkit.fluxcd.io/v1", "OCIRepository", "infra", "portal")
	owned := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "generated", Namespace: pm.Namespace, UID: "generated-uid"}}
	external := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "external", Namespace: pm.Namespace, UID: "external-uid"}}
	cl := fake.NewClientBuilder().WithScheme(cleanupTestScheme(t)).WithObjects(pm, source, owned, external).Build()
	inv := &ownership.Inventory{Phase: "sources", Entries: []ownership.Entry{cleanupTestEntry(source, "infra", ""), {Target: "runtime", APIVersion: "v1", Kind: "Secret", Namespace: owned.Namespace, Name: owned.Name, UID: owned.UID}}}
	require.NoError(t, ownership.Save(t.Context(), cl, pm, inv))
	result, err := NewCleanup(cl, cl, nil, "").Finalize(t.Context(), pm)
	require.NoError(t, err)
	require.True(t, result.IsStopWithRequeue())
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(owned), owned))
	// Each pass uses a new coordinator to prove phase and targets survive restart.
	result, err = NewCleanup(cl, cl, nil, "").Finalize(t.Context(), pm)
	require.NoError(t, err)
	require.True(t, result.IsStopWithRequeue())
	result, err = NewCleanup(cl, cl, nil, "").Finalize(t.Context(), pm)
	require.NoError(t, err)
	require.True(t, result.IsContinue())
	require.Zero(t, result.Requeue())
	completed := &corev1.ConfigMap{}
	require.NoError(t, cl.Get(t.Context(), ownership.Key(pm), completed))
	require.Equal(t, pm.UID, completed.OwnerReferences[0].UID)
	checkpoint, err := ownership.Load(t.Context(), cl, pm)
	require.NoError(t, err)
	require.Equal(t, "complete", checkpoint.Phase)
	_, err = NewCleanup(cl, cl, nil, "").Finalize(t.Context(), pm)
	require.NoError(t, err, "restart after cleanup must not reopen removed APIs")
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(external), external))
}

func cleanupHelmData(t *testing.T, manifest string, compressed bool) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]string{"manifest": manifest})
	require.NoError(t, err)
	if compressed {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		_, err := gz.Write(data)
		require.NoError(t, err)
		require.NoError(t, gz.Close())
		data = b.Bytes()
	}
	return []byte(base64.StdEncoding.EncodeToString(data))
}

func TestCleanup_HelmManifestDecodesStorageAndRejectsCorruption(t *testing.T) {
	for _, tc := range []struct {
		name      string
		data      []byte
		wantError bool
	}{
		{name: "gzip storage", data: cleanupHelmData(t, "kind: Database\n", true)},
		{name: "legacy uncompressed storage", data: cleanupHelmData(t, "kind: Database\n", false)},
		{name: "invalid base64", data: []byte("!invalid"), wantError: true},
		{name: "invalid JSON", data: []byte(base64.StdEncoding.EncodeToString([]byte("invalid"))), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest, err := helmManifest(tc.data)
			if tc.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "kind: Database\n", manifest)
		})
	}
}

func TestCleanup_CaptureHelmRetainedDatabaseAndGeneratedSecretsLeavesVolumes(t *testing.T) {
	pm := cleanupTestMesh()
	release := cleanupTestObject("helm.toolkit.fluxcd.io/v2", "HelmRelease", "infra", "infra")
	require.NoError(t, unstructured.SetNestedField(release.Object, "infra", "spec", "releaseName"))
	require.NoError(t, unstructured.SetNestedField(release.Object, "platform", "spec", "targetNamespace"))
	require.NoError(t, unstructured.SetNestedMap(release.Object, map[string]any{"secretRef": map[string]any{"name": "runtime"}}, "spec", "kubeConfig"))
	database := cleanupTestObject("postgresql.cnpg.io/v1", "Database", "platform", "keycloak")
	cluster := cleanupTestObject(database.GetAPIVersion(), "Cluster", "platform", "postgres")
	for _, obj := range []*unstructured.Unstructured{database, cluster} {
		obj.SetAnnotations(map[string]string{"meta.helm.sh/release-name": "infra", "meta.helm.sh/release-namespace": "platform", "helm.sh/resource-policy": "keep"})
	}
	foreign := cleanupTestObject(database.GetAPIVersion(), "Database", "platform", "foreign")
	foreign.SetAnnotations(map[string]string{"meta.helm.sh/release-name": "other"})
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "postgres-1", Namespace: "platform", UID: "pvc-uid", Labels: map[string]string{"cnpg.io/cluster": "postgres"}}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "volume"}}
	pv := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "volume", UID: "pv-uid", Annotations: map[string]string{"pv.kubernetes.io/provisioned-by": "test-driver"}}, Spec: corev1.PersistentVolumeSpec{PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimRetain, ClaimRef: &corev1.ObjectReference{Name: pvc.Name, Namespace: pvc.Namespace, UID: pvc.UID}}}
	generated := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "postgres-app", Namespace: "platform", UID: "secret-uid", Labels: map[string]string{"cnpg.io/cluster": "postgres"}}}
	manifest := "apiVersion: postgresql.cnpg.io/v1\nkind: Database\nmetadata: {name: keycloak, namespace: platform}\n---\napiVersion: postgresql.cnpg.io/v1\nkind: Cluster\nmetadata: {name: postgres, namespace: platform}\n---\napiVersion: postgresql.cnpg.io/v1\nkind: Database\nmetadata: {name: foreign, namespace: platform}\n"
	storage := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sh.helm.release.v1.infra.v1", Namespace: "platform", Labels: map[string]string{"owner": "helm", "name": "infra"}}, Data: map[string][]byte{"release": cleanupHelmData(t, manifest, true)}}
	s := cleanupTestScheme(t)
	runtimeClient := fake.NewClientBuilder().WithScheme(s).WithObjects(pm, database, cluster, foreign, pvc, pv, generated, storage).Build()
	runtimeConfig := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "runtime", Namespace: "infra"}, Data: map[string][]byte{"value": []byte("apiVersion: v1\nkind: Config\ncurrent-context: runtime\ncontexts:\n- name: runtime\n  context: {cluster: runtime, user: runtime}\nclusters:\n- name: runtime\n  cluster: {server: 'https://runtime.example'}\nusers:\n- name: runtime\n  user: {token: test}\n")}}
	infraClient := fake.NewClientBuilder().WithScheme(s).WithObjects(release, runtimeConfig).Build()
	err := NewCleanup(runtimeClient, infraClient, nil, "", "https://runtime.example", "https://infra.example").captureRelease(t.Context(), pm, cleanupTestEntry(release, "infra", ""), release)
	require.NoError(t, err)
	inv, err := ownership.Load(t.Context(), runtimeClient, pm)
	require.NoError(t, err)
	got := map[string]ownership.Entry{}
	for _, e := range inv.Entries {
		require.Equal(t, "runtime", e.Target)
		got[e.Kind+"/"+e.Name] = e
	}
	require.Len(t, got, 3)
	require.Contains(t, got, "Database/keycloak")
	require.Contains(t, got, "Cluster/postgres")
	require.Contains(t, got, "Secret/postgres-app")
	require.NotContains(t, got, "Database/foreign")
	require.Equal(t, "secrets", got["Secret/postgres-app"].Phase)
	// Volumes hold user data needed for backup and recovery: never recorded,
	// never reclaimed.
	require.NotContains(t, got, "PersistentVolumeClaim/postgres-1")
	require.NotContains(t, got, "PersistentVolume/volume")
	require.NoError(t, runtimeClient.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(pv), pv))
	require.Equal(t, corev1.PersistentVolumeReclaimRetain, pv.Spec.PersistentVolumeReclaimPolicy)
}

func TestCleanup_CaptureArgoInventoryPreservesUnrelatedResources(t *testing.T) {
	pm := cleanupTestMesh()
	app := cleanupTestObject("argoproj.io/v1alpha1", "Application", "argocd", "infra")
	require.NoError(t, unstructured.SetNestedField(app.Object, "https://runtime.example", "spec", "destination", "server"))
	require.NoError(t, unstructured.SetNestedSlice(app.Object, []any{map[string]any{"group": "postgresql.cnpg.io", "version": "v1", "kind": "Database", "name": "owned", "namespace": "platform"}, map[string]any{"group": "postgresql.cnpg.io", "version": "v1", "kind": "Database", "name": "unrelated", "namespace": "platform"}}, "status", "resources"))
	owned := cleanupTestObject("postgresql.cnpg.io/v1", "Database", "platform", "owned")
	owned.SetAnnotations(map[string]string{"argocd.argoproj.io/tracking-id": "infra:postgresql.cnpg.io/Database:platform/owned"})
	unrelated := cleanupTestObject(owned.GetAPIVersion(), owned.GetKind(), owned.GetNamespace(), "unrelated")
	unrelated.SetAnnotations(map[string]string{"argocd.argoproj.io/tracking-id": "other:postgresql.cnpg.io/Database:platform/unrelated"})
	s := cleanupTestScheme(t)
	runtimeClient := fake.NewClientBuilder().WithScheme(s).WithObjects(pm, owned, unrelated).Build()
	infraClient := fake.NewClientBuilder().WithScheme(s).WithObjects(app).Build()
	require.NoError(t, NewCleanup(runtimeClient, infraClient, nil, "", "https://runtime.example", "https://infra.example").captureRelease(t.Context(), pm, cleanupTestEntry(app, "infra", ""), app))
	inv, err := ownership.Load(t.Context(), runtimeClient, pm)
	require.NoError(t, err)
	require.Len(t, inv.Entries, 1)
	require.Equal(t, owned.GetUID(), inv.Entries[0].UID)
	require.Equal(t, "runtime", inv.Entries[0].Target)
}
