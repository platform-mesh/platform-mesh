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
	"context"
	"encoding/json"
	"os"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// These existing scenarios render service HelmReleases and verify their dependencies remain deployable.
const serviceFixturePath = "testdata/default-services.yaml"
const platformMeshNamespace = "platform-mesh-system"

func loadServiceFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(serviceFixturePath)
	require.NoError(t, err)
	return string(raw)
}

func componentNames(t *testing.T, servicesYAML string) []string {
	t.Helper()
	var fixture struct {
		Services map[string]any `json:"services"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(servicesYAML), &fixture))
	names := []string{}
	for name := range fixture.Services {
		for _, defaults := range DefaultImageResources {
			if string(defaults.ServiceName) == name && len(defaults.ImageResources) > 0 {
				names = append(names, name)
				break
			}
		}
	}
	sort.Strings(names)
	return names
}

func newSubroutineForServices(t *testing.T, servicesYAML, namespace string) (*DeploymentSubroutine, *pmcorev1alpha1.PlatformMesh) {
	t.Helper()
	return newSubroutineWithServices(t, servicesYAML, "platform-mesh", namespace, config.RemoteClusterConfig{})
}

// shippedServices defines the services exercised by the dependency graph scenarios.
// Enablement is explicit in the CR and independent of the service values.
func shippedServices() *pmcorev1alpha1.ServicesConfiguration {
	return &pmcorev1alpha1.ServicesConfiguration{
		AccountOperator:                  &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		ExtensionManagerOperator:         &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		Infra:                            &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		IAMUI:                            &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		IAMService:                       &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		KCPOperator:                      &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		KubernetesGraphQLGateway:         &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		OpenFGA:                          &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		Portal:                           &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		PMOpenFGAAuthzWebhook:            &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		PMOpenFGAOperator:                &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		ProviderOperator:                 &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		ExtensionManagerVirtualWorkspace: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		Marketplace:                      &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		MarketplaceUI:                    &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
	}
}

// disableServiceInCR updates a named service without duplicating the API's field catalogue.
func disableServiceInCR(t *testing.T, services *pmcorev1alpha1.ServicesConfiguration, name string) {
	t.Helper()
	raw, err := json.Marshal(map[string]pmcorev1alpha1.ServiceConfiguration{
		name: {Enabled: false},
	})
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	require.NoError(t, decoder.Decode(services))
}

// renderedGraph maps each rendered HelmRelease to the releases it depends on.
type renderedGraph map[string][]string

// renderHelmReleaseGraph renders every FluxCD HelmRelease for the service configuration.
func renderHelmReleaseGraph(t *testing.T, sub *DeploymentSubroutine, inst *pmcorev1alpha1.PlatformMesh) renderedGraph {
	t.Helper()
	ctx := context.Background()

	log := testLogger(t)
	graph := renderedGraph{}

	collect := func(path string, vars map[string]any) {
		objs, err := sub.renderTemplateFile(path, vars, log)
		require.NoError(t, err, "rendering %s", path)
		for _, obj := range objs {
			if obj.GetKind() != "HelmRelease" {
				continue
			}
			namespace := obj.GetNamespace()

			deps := []string{}
			spec, _ := obj.Object["spec"].(map[string]any)
			if raw, ok := spec["dependsOn"].([]any); ok {
				for _, entry := range raw {
					// Same resolution the operator applies when it prunes.
					if key, resolvable := dependencyKey(entry, namespace); resolvable {
						deps = append(deps, key)
					}
				}
			}
			graph[helmReleaseKey(namespace, obj.GetName())] = deps
		}
	}

	// Component services: gotemplates/components/infra/helmreleases.yaml
	componentVars, _, err := sub.buildComponentsTemplateVars(ctx, inst, apiextensionsv1.JSON{})
	require.NoError(t, err)
	collect("components/infra/helmreleases.yaml", componentVars)

	return graph
}

// The core invariant: every declared dependency must be a release we actually render.
func assertNoDanglingDependencies(t *testing.T, graph renderedGraph) {
	t.Helper()
	for release, deps := range graph {
		for _, dep := range deps {
			_, exists := graph[dep]
			assert.True(t, exists,
				"HelmRelease %s depends on %s, which is never rendered — it would hang in DependencyNotReady", release, dep)
		}
	}
}

func Test_ServiceConfiguration_HasNoDanglingDependencies(t *testing.T) {
	ns := platformMeshNamespace
	shipped := loadServiceFixture(t)

	sub, inst := newSubroutineForServices(t, shipped, ns)
	inst.Spec.Services = shippedServices()
	graph := renderHelmReleaseGraph(t, sub, inst)

	require.NotEmpty(t, graph, "the service fixture must render HelmReleases")
	assertNoDanglingDependencies(t, graph)
	assert.NotContains(t, graph, helmReleaseKey(ns, "observability"),
		"the default CR fixture omits observability")

	sub, inst = newSubroutineForServices(t, shipped, ns)
	inst.Spec.Services = shippedServices()
	inst.Spec.Services.Observability = &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
	graph = renderHelmReleaseGraph(t, sub, inst)
	assertNoDanglingDependencies(t, graph)
}

// Switching a component off must never leave another release waiting on it.
func Test_DisablingComponent_LeavesRemainingStackDeployable(t *testing.T) {
	ns := platformMeshNamespace
	sub, inst := newSubroutineForServices(t, loadServiceFixture(t), ns)
	inst.Spec.Services = shippedServices()
	inst.Spec.Services.Observability = &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
	disableServiceInCR(t, inst.Spec.Services, "observability")
	graph := renderHelmReleaseGraph(t, sub, inst)
	assert.NotContains(t, graph, helmReleaseKey(ns, "observability"))
	require.NotEmpty(t, graph, "the rest of the platform must still render")
	assertNoDanglingDependencies(t, graph)
}

// Sweep every supported service in the fixture using the existing enablement scenarios.
func Test_DisablingAnySingleComponent_LeavesNoDanglingDependencies(t *testing.T) {
	fixture := loadServiceFixture(t)
	services := shippedServices()
	observabilityServices := services.DeepCopy()
	observabilityServices.Observability = &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
	variants := []struct {
		name     string
		services *pmcorev1alpha1.ServicesConfiguration
	}{
		{name: "default", services: services},
		{name: "with-observability", services: observabilityServices},
	}
	for _, variant := range variants {
		for _, component := range componentNames(t, fixture) {
			t.Run(variant.name+"/"+component, func(t *testing.T) {
				sub, inst := newSubroutineForServices(t, fixture, platformMeshNamespace)
				inst.Spec.Services = variant.services.DeepCopy()
				disableServiceInCR(t, inst.Spec.Services, component)
				assertNoDanglingDependencies(t, renderHelmReleaseGraph(t, sub, inst))
			})
		}
	}
}
