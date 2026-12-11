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
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func (s *DeploymentProcessTestSuite) Test_Finalize_RemovesWhatProcessApplied() {
	ns := "platform-mesh-system"
	operatorCfg := s.newOperatorConfig()
	ctx := s.newContext(operatorCfg)

	inst := &pmcorev1alpha1.PlatformMesh{
		ObjectMeta: metav1.ObjectMeta{Name: "platform-mesh", Namespace: ns},
		Spec: pmcorev1alpha1.PlatformMeshSpec{
			Exposure: &pmcorev1alpha1.ExposureConfig{BaseDomain: "localhost", Port: 8443, Protocol: "https"},
		},
	}
	profileCM := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "platform-mesh-profile", Namespace: ns},
		Data:       map[string]string{profileConfigMapKey: testProfile},
	}
	cl := fake.NewClientBuilder().WithScheme(s.scheme).WithObjects(inst, profileCM).WithStatusSubresource(inst).WithReturnManagedFields().Build()
	s.Require().NoError(cl.Create(ctx, s.newFluxCDReadyCertManager(ns)))
	s.Require().NoError(cl.Create(ctx, s.newReadyRootShard(ns)))
	s.Require().NoError(cl.Create(ctx, s.newReadyFrontProxy(ns)))
	s.seedCertManagerCRDs(ctx, cl)

	sub := &DeploymentSubroutine{
		clientRuntime: cl,
		clientInfra:   cl,
		cfg:           &pmconfig.CommonServiceConfig{IsLocal: true},
		cfgOperator:   &operatorCfg,
		gotemplates:   os.DirFS(filepath.Join(s.tmpDir, "gotemplates")),
		k8sManifests:  os.DirFS(filepath.Join(s.tmpDir, "manifests/k8s")),
	}
	_, err := sub.Process(ctx, inst)
	s.Require().NoError(err)

	rendered := []ctrlruntimeclient.ObjectKey{
		{Namespace: ns, Name: "cert-manager-rendered"},
		{Namespace: ns, Name: "cert-manager-runtime-rendered"},
	}
	for _, key := range rendered {
		s.Require().NoError(cl.Get(ctx, key, &corev1.ConfigMap{}), "Process applies %s", key.Name)
	}

	// Delete finds objects by rendering, not by remembering: it has to render exactly what Process applied.
	templateVars, err := TemplateVars(ctx, inst, cl)
	s.Require().NoError(err)
	desired, _, err := sub.desiredObjects(ctx, inst, templateVars)
	s.Require().NoError(err)
	got := make([]string, 0, len(desired))
	for _, o := range desired {
		got = append(got, o.obj.GetKind()+"/"+o.obj.GetNamespace()+"/"+o.obj.GetName())
	}
	s.ElementsMatch([]string{"ConfigMap/" + ns + "/cert-manager-rendered", "ConfigMap/" + ns + "/cert-manager-runtime-rendered"}, got)
	// The fake API server records who applied an object, like a real one.
	// An object of the same name that the operator did not apply must survive.
	foreign := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cert-manager-rendered", Namespace: "other"}}
	s.Require().NoError(cl.Create(ctx, foreign))

	// Every group is deleted in one pass and seen gone in the next.
	done := false
	for pass := 0; pass < 10 && !done; pass++ {
		result, err := sub.Finalize(ctx, inst)
		s.Require().NoError(err)
		done = result.IsContinue()
	}
	s.True(done, "Finalize completes once everything is gone")

	for _, key := range rendered {
		s.True(apierrors.IsNotFound(cl.Get(ctx, key, &corev1.ConfigMap{})), "Finalize removes %s", key.Name)
	}
	s.NoError(cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(foreign), &corev1.ConfigMap{}))
}

func teardownTestObject(kind, name string) teardownObject {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion("v1")
	obj.SetKind(kind)
	obj.SetName(name)
	obj.SetNamespace("platform-mesh")
	return teardownObject{obj: obj}
}

func TestTeardownGroups_RemoveDependentsFirstThenControllersSourcesAndResources(t *testing.T) {
	release := func(name, stage string, dependsOn ...string) teardownObject {
		o := teardownTestObject("HelmRelease", name)
		o.stage = stage
		for _, d := range dependsOn {
			deps, _, _ := unstructured.NestedSlice(o.obj.Object, "spec", "dependsOn")
			_ = unstructured.SetNestedSlice(o.obj.Object, append(deps, map[string]any{"name": d}), "spec", "dependsOn")
		}
		_ = unstructured.SetNestedField(o.obj.Object, name, "spec", "chartRef", "name")
		_ = unstructured.SetNestedField(o.obj.Object, "OCIRepository", "spec", "chartRef", "kind")
		return o
	}
	resource := teardownTestObject("Resource", "portal-chart")
	resource.obj.SetAPIVersion("delivery.ocm.software/v1alpha1")
	resource.stage = "components-runtime"

	rendered := []teardownObject{
		release("kcp-operator", "components-infra"),
		release("portal", "components-infra", "infra"),
		release("infra", "components-infra", "kcp-operator"),
		release("cert-manager", "infra"),
		resource,
	}
	services := map[string]any{}
	webhook := []teardownObject{teardownTestObject("Secret", "webhook")}

	names := make([][]string, 0, 7)
	for _, group := range teardownGroups(rendered, services, webhook) {
		names = append(names, nil)
		for _, o := range group {
			names[len(names)-1] = append(names[len(names)-1], o.obj.GetKind()+"/"+o.obj.GetName())
		}
	}

	require.Equal(t, [][]string{
		{"HelmRelease/portal"},
		{"HelmRelease/infra"},
		{"HelmRelease/kcp-operator"},
		{"HelmRelease/cert-manager"},
		{"Resource/portal-chart"},
		{"OCIRepository/kcp-operator", "OCIRepository/portal", "OCIRepository/infra", "OCIRepository/cert-manager"},
		{"Secret/webhook"},
	}, names)
}

func TestRemoveObjects_LeavesObjectsTheOperatorDidNotApply(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	applied := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "applied", Namespace: "ns", ManagedFields: managedBy("platform-mesh-resource-portal", metav1.ManagedFieldsOperationApply)}}
	foreign := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "foreign", Namespace: "ns", ManagedFields: managedBy("kubectl", metav1.ManagedFieldsOperationUpdate)}}
	derived := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "issued", Namespace: "ns"}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(applied, foreign, derived).WithReturnManagedFields().Build()

	object := func(kind, name string, derived bool) teardownObject {
		o := teardownTestObject(kind, name)
		o.obj.SetNamespace("ns")
		o.client, o.derived = cl, derived
		return o
	}
	pending, err := removeObjects(t.Context(), []teardownObject{
		object("ConfigMap", "applied", false),
		object("ConfigMap", "foreign", false),
		object("Secret", "issued", true),
		object("ConfigMap", "absent", false),
	})
	require.NoError(t, err)
	require.True(t, pending, "an object that was deleted is still observed once")

	require.True(t, apierrors.IsNotFound(cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(applied), &corev1.ConfigMap{})))
	require.True(t, apierrors.IsNotFound(cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(derived), &corev1.Secret{})))
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(foreign), &corev1.ConfigMap{}))

	pending, err = removeObjects(t.Context(), []teardownObject{object("ConfigMap", "applied", false), object("ConfigMap", "foreign", false)})
	require.NoError(t, err)
	require.False(t, pending, "nothing of ours is left, the foreign object does not hold teardown back")
}

func TestRetainVolumes_DetachesOwnersAndNeverDeletesVolumes(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	owned := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: "db-1", Namespace: "platform-mesh",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "db", UID: "cluster-uid"}},
	}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-db"}}
	unrelated := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "elsewhere",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", Name: "p", UID: "pod-uid"}}}}
	volume := &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: "pv-db"}, Spec: corev1.PersistentVolumeSpec{PersistentVolumeReclaimPolicy: corev1.PersistentVolumeReclaimDelete}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(owned, unrelated, volume).Build()
	sub := &DeploymentSubroutine{clientRuntime: cl, clientInfra: cl}

	release := teardownTestObject("HelmRelease", "infra")
	require.NoError(t, unstructured.SetNestedField(release.obj.Object, "platform-mesh", "spec", "targetNamespace"))
	namespaceless := teardownTestObject("HelmRelease", "no-ns")
	namespaceless.obj.SetNamespace("")
	require.NoError(t, sub.retainVolumes(t.Context(), []teardownObject{release, namespaceless}))

	got := &corev1.PersistentVolumeClaim{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(owned), got))
	require.Empty(t, got.OwnerReferences, "garbage collection can no longer follow the owner to the claim")
	require.Equal(t, "pv-db", got.Spec.VolumeName)
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(unrelated), got))
	require.Len(t, got.OwnerReferences, 1, "claims outside the deployed namespaces are left alone")
	pv := &corev1.PersistentVolume{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(volume), pv))
	require.Equal(t, corev1.PersistentVolumeReclaimDelete, pv.Spec.PersistentVolumeReclaimPolicy, "volumes are not modified")
}

// managedBy is what the API server records for an object a manager wrote.
func managedBy(manager string, operation metav1.ManagedFieldsOperationType) []metav1.ManagedFieldsEntry {
	return []metav1.ManagedFieldsEntry{{APIVersion: "v1", Manager: manager, Operation: operation, FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1("{}")}}
}

func TestTeardownRank_RemovesReleasesBeforeTheOnesTheyDependOn(t *testing.T) {
	release := func(name string, dependsOn ...string) teardownObject {
		o := teardownTestObject("HelmRelease", name)
		deps := make([]any, 0, len(dependsOn))
		for _, d := range dependsOn {
			deps = append(deps, map[string]any{"name": d})
		}
		if len(deps) > 0 {
			require.NoError(t, unstructured.SetNestedSlice(o.obj.Object, deps, "spec", "dependsOn"))
		}
		return o
	}
	rendered := []teardownObject{release("kcp-operator"), release("infra", "kcp-operator"), release("portal", "infra"), release("gateway")}
	rank := func(name string) int {
		for _, o := range rendered {
			if o.obj.GetName() == name {
				return teardownRank(o.obj, rendered, nil)
			}
		}
		return -1
	}
	require.Greater(t, rank("portal"), rank("infra"))
	require.Greater(t, rank("infra"), rank("kcp-operator"))
	require.Equal(t, 0, rank("gateway"))

	app := teardownTestObject("Application", "portal")
	require.Equal(t, 3, teardownRank(app.obj, nil, map[string]any{"portal": map[string]any{"syncWave": 3}}), "ArgoCD keeps its sync waves")
}

func TestCrdProvidersLast_RemovesReleasesShippingCRDsAfterTheOthers(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	crd := &unstructured.Unstructured{}
	crd.SetAPIVersion("apiextensions.k8s.io/v1")
	crd.SetKind("CustomResourceDefinition")
	crd.SetName("clusteraccesses.gateway.example.io")
	crd.SetAnnotations(map[string]string{"meta.helm.sh/release-name": "gateway", "meta.helm.sh/release-namespace": "platform-mesh"})
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(crd).Build()
	sub := &DeploymentSubroutine{clientRuntime: cl, clientInfra: cl}

	gateway, marketplace := teardownTestObject("HelmRelease", "gateway"), teardownTestObject("HelmRelease", "marketplace")
	steps, err := sub.crdProvidersLast(t.Context(), []teardownObject{gateway, marketplace})
	require.NoError(t, err)
	require.Len(t, steps, 2)
	require.Equal(t, "marketplace", steps[0][0].obj.GetName(), "the consumer goes first")
	require.Equal(t, "gateway", steps[1][0].obj.GetName(), "the release shipping the CRD goes once the consumer is gone")
}
