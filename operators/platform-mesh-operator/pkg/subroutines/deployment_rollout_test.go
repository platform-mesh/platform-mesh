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
	"os"
	"path/filepath"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// withOCMService adds one OCM-fed service to the test templates: a chart
// Resource and the HelmRelease it feeds.
func (s *DeploymentProcessTestSuite) withOCMService() {
	s.writeFile("gotemplates/components/runtime/ocm-chart-resources.yaml", `{{- if .values }}
apiVersion: delivery.ocm.software/v1alpha1
kind: Resource
metadata:
  name: svc-chart
  namespace: {{ .releaseNamespace }}
  labels:
    artifact: chart
    repo: oci
spec:
  componentRef:
    name: platform-mesh
{{- end }}
`)
	s.writeFile("gotemplates/components/infra/helmreleases.yaml", `{{- if .values }}
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: svc
  namespace: {{ .deploymentNamespace }}
spec:
  chartRef:
    kind: OCIRepository
    name: svc
    namespace: {{ .deploymentNamespace }}
  values:
    replicas: 1
{{- end }}
`)
}

func (s *DeploymentProcessTestSuite) newOCMFixture(ns string) (context.Context, ctrlruntimeclient.Client, *DeploymentSubroutine, *pmcorev1alpha1.PlatformMesh) {
	s.withOCMService()
	operatorCfg := s.newOperatorConfig()
	ctx := s.newContext(operatorCfg)
	inst := &pmcorev1alpha1.PlatformMesh{
		ObjectMeta: metav1.ObjectMeta{Name: "platform-mesh", Namespace: ns},
		Spec: pmcorev1alpha1.PlatformMeshSpec{
			Exposure: &pmcorev1alpha1.ExposureConfig{BaseDomain: "localhost", Port: 8443, Protocol: "https"},
			OCM:      &pmcorev1alpha1.OCMConfig{Component: &pmcorev1alpha1.ComponentConfig{Name: "platform-mesh"}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(s.scheme).WithObjects(inst).WithStatusSubresource(inst).Build()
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
	return ctx, cl, sub, inst
}

// resolve sets the status the OCM controller reports on a resolved object.
func (s *DeploymentProcessTestSuite) resolve(ctx context.Context, cl ctrlruntimeclient.Client, obj *unstructured.Unstructured, status map[string]any) {
	status["observedGeneration"] = obj.GetGeneration()
	status["conditions"] = []any{map[string]any{"type": "Ready", "status": "True"}}
	obj.Object["status"] = status
	s.Require().NoError(cl.Update(ctx, obj))
}

func (s *DeploymentProcessTestSuite) exists(ctx context.Context, cl ctrlruntimeclient.Client, gvk schema.GroupVersionKind, ns, name string) bool {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: ns, Name: name}, obj)
	if apierrors.IsNotFound(err) {
		return false
	}
	s.Require().NoError(err)
	return true
}

// An unresolved Component holds back only what OCM feeds: everything else is
// applied, and the chain goes on.
func (s *DeploymentProcessTestSuite) Test_Process_ComponentNotResolved_HoldsOnlyOCMFedReleases() {
	ns := "platform-mesh-system"
	ctx, cl, sub, inst := s.newOCMFixture(ns)

	result, err := sub.Process(ctx, inst)

	s.NoError(err)
	s.True(result.IsPending(), "a held-back release must not stop the subroutine chain")
	s.True(s.exists(ctx, cl, schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, ns, "cert-manager-rendered"), "objects OCM does not feed are still applied")
	s.False(s.exists(ctx, cl, ocmResourceGVK, ns, "svc-chart"), "Resources are not re-applied while the Component is unresolved")
	s.False(s.exists(ctx, cl, helmReleaseGVKForTest, ns, "svc"), "the HelmRelease OCM feeds is held back")
}

// A HelmRelease is held back until its chart Resource reports the target
// release, and then applied once, pointing at the pinned chart.
func (s *DeploymentProcessTestSuite) Test_Process_HoldsReleaseUntilInputsResolved() {
	ns := "platform-mesh-system"
	ctx, cl, sub, inst := s.newOCMFixture(ns)

	component := &unstructured.Unstructured{}
	component.SetGroupVersionKind(ocmComponentGVK)
	component.SetNamespace(ns)
	component.SetName("platform-mesh")
	s.Require().NoError(cl.Create(ctx, component))
	s.resolve(ctx, cl, component, map[string]any{"component": map[string]any{"version": newRelease}})

	result, err := sub.Process(ctx, inst)
	s.NoError(err)
	s.True(result.IsPending(), "the chart Resource is not resolved yet")
	s.False(s.exists(ctx, cl, helmReleaseGVKForTest, ns, "svc"))

	chart := &unstructured.Unstructured{}
	chart.SetGroupVersionKind(ocmResourceGVK)
	s.Require().NoError(cl.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: ns, Name: "svc-chart"}, chart))
	fence, _, _ := unstructured.NestedString(chart.Object, "spec", "additionalStatusFields", ReleaseFenceField)
	s.Equal("'"+newRelease+"'", fence, "the Resource is stamped with the target release")
	s.resolve(ctx, cl, chart, map[string]any{
		"resource": map[string]any{
			"version": newRelease,
			"access":  map[string]any{"imageReference": "http://registry:5000/charts/svc:" + newRelease},
		},
		"additional": map[string]any{ReleaseFenceField: newRelease},
	})

	result, err = sub.Process(ctx, inst)
	s.NoError(err)
	s.True(result.IsContinue(), "nothing is held back any more")

	hr := &unstructured.Unstructured{}
	hr.SetGroupVersionKind(helmReleaseGVKForTest)
	s.Require().NoError(cl.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: ns, Name: "svc"}, hr))
	pinned, err := PinnedOCIRepositoryName("svc", chart)
	s.Require().NoError(err)
	chartRef, _, _ := unstructured.NestedString(hr.Object, "spec", "chartRef", "name")
	s.Equal(pinned, chartRef)
	s.Equal(newRelease, hr.GetAnnotations()[ReleaseAnnotation])

	// A suspend set by hand (flux suspend) survives the next apply.
	patch := ctrlruntimeclient.MergeFrom(hr.DeepCopy())
	s.Require().NoError(unstructured.SetNestedField(hr.Object, true, "spec", "suspend"))
	s.Require().NoError(cl.Patch(ctx, hr, patch, ctrlruntimeclient.FieldOwner("flux")))

	result, err = sub.Process(ctx, inst)
	s.NoError(err)
	s.True(result.IsContinue())
	s.Require().NoError(cl.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: ns, Name: "svc"}, hr))
	suspend, _, _ := unstructured.NestedBool(hr.Object, "spec", "suspend")
	s.True(suspend, "the operator does not resume a release suspended by hand")
}

var helmReleaseGVKForTest = schema.GroupVersionKind{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"}
