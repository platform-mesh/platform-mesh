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
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/platform-mesh-operator/gotemplates"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

type DeploymentFuncsTestSuite struct {
	suite.Suite
}

func TestDeploymentFuncsTestSuite(t *testing.T) {
	suite.Run(t, new(DeploymentFuncsTestSuite))
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_StringWithTemplate() {
	templateData := map[string]any{
		"namespace": "prod",
		"config": map[string]any{
			"clusterName": "cluster-1",
			"syncWave":    "10",
		},
	}

	tests := []struct {
		name     string
		input    any
		expected any
	}{
		{
			name:     "simple template",
			input:    "ns-{{ .namespace }}",
			expected: "ns-prod",
		},
		{
			name:     "nested map access",
			input:    "wave-{{ .config.syncWave }}",
			expected: "wave-10",
		},
		{
			name:     "multiple templates in string",
			input:    "{{ .namespace }}-{{ .config.clusterName }}",
			expected: "prod-cluster-1",
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			result, err := renderTemplatesInValue(tt.input, templateData)
			s.NoError(err)
			s.Equal(tt.expected, result)
		})
	}
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_StringWithoutTemplate() {
	templateData := map[string]any{
		"namespace": "prod",
	}

	tests := []struct {
		name     string
		input    any
		expected any
	}{
		{
			name:     "plain string",
			input:    "plain-text",
			expected: "plain-text",
		},
		{
			name:     "string with single brace",
			input:    "value with { single brace",
			expected: "value with { single brace",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			result, err := renderTemplatesInValue(tt.input, templateData)
			s.NoError(err)
			s.Equal(tt.expected, result)
		})
	}
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_MapWithNestedTemplates() {
	templateData := map[string]any{
		"namespace": "prod",
		"config": map[string]any{
			"clusterName": "cluster-1",
		},
	}

	input := map[string]any{
		"name":  "{{ .config.clusterName }}",
		"port":  8080,
		"label": "static-value",
		"nested": map[string]any{
			"ns": "{{ .namespace }}",
		},
	}

	result, err := renderTemplatesInValue(input, templateData)
	s.NoError(err)

	resultMap := result.(map[string]any)
	s.Equal("cluster-1", resultMap["name"])
	s.Equal(8080, resultMap["port"])
	s.Equal("static-value", resultMap["label"])

	nestedMap := resultMap["nested"].(map[string]any)
	s.Equal("prod", nestedMap["ns"])
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_SliceWithTemplates() {
	templateData := map[string]any{
		"namespace": "prod",
		"env":       "production",
	}

	input := []any{"{{ .namespace }}", "static", "{{ .env }}"}

	result, err := renderTemplatesInValue(input, templateData)
	s.NoError(err)

	resultSlice := result.([]any)
	s.Equal("prod", resultSlice[0])
	s.Equal("static", resultSlice[1])
	s.Equal("production", resultSlice[2])
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_NonStringValues() {
	templateData := map[string]any{
		"namespace": "prod",
	}

	tests := []struct {
		name     string
		input    any
		expected any
	}{
		{
			name:     "integer",
			input:    42,
			expected: 42,
		},
		{
			name:     "float",
			input:    3.14,
			expected: 3.14,
		},
		{
			name:     "bool true",
			input:    true,
			expected: true,
		},
		{
			name:     "bool false",
			input:    false,
			expected: false,
		},
		{
			name:     "nil",
			input:    nil,
			expected: nil,
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			result, err := renderTemplatesInValue(tt.input, templateData)
			s.NoError(err)
			s.Equal(tt.expected, result)
		})
	}
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_InvalidTemplate() {
	templateData := map[string]any{
		"namespace": "prod",
	}

	// Invalid template syntax - should return original value without error
	input := "{{ .namespace"
	result, err := renderTemplatesInValue(input, templateData)
	s.NoError(err)
	s.Equal(input, result)
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_MissingVariable() {
	templateData := map[string]any{
		"namespace": "prod",
	}

	// Missing variable - template execution should handle gracefully
	input := "value-{{ .missing }}"
	result, err := renderTemplatesInValue(input, templateData)
	s.NoError(err)
	// Should render with empty value for missing key
	s.Equal("value-<no value>", result)
}

func (s *DeploymentFuncsTestSuite) Test_renderTemplatesInValue_WithTemplateFunctions() {
	templateData := map[string]any{
		"value":   "",
		"present": "exists",
	}

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "default function with empty value",
			input:    "{{ default \"fallback\" .value }}",
			expected: "fallback",
		},
		{
			name:     "default function with present value",
			input:    "{{ default \"fallback\" .present }}",
			expected: "exists",
		},
		{
			name:     "or function",
			input:    "{{ or .value .present }}",
			expected: "exists",
		},
		{
			name:     "not function with empty",
			input:    "{{ if not .value }}empty{{ else }}has-value{{ end }}",
			expected: "empty",
		},
	}

	for _, tt := range tests {
		s.Run(tt.name, func() {
			result, err := renderTemplatesInValue(tt.input, templateData)
			s.NoError(err)
			s.Equal(tt.expected, result)
		})
	}
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_NilServices() {
	err := calculateSyncWaves(nil)
	s.NoError(err)
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_EmptyServices() {
	services := map[string]any{}
	err := calculateSyncWaves(services)
	s.NoError(err)
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_NoDependencies() {
	services := map[string]any{
		"serviceA": map[string]any{
			"enabled": true,
		},
		"serviceB": map[string]any{
			"enabled": true,
		},
		"serviceC": map[string]any{
			"enabled": true,
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// All services should be at wave 0
	for name, svc := range services {
		svcMap := svc.(map[string]any)
		s.Equal(0, svcMap["syncWave"], "service %s should be wave 0", name)
	}
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_WithDependencies() {
	services := map[string]any{
		"database": map[string]any{
			"enabled": true,
		},
		"cache": map[string]any{
			"enabled": true,
		},
		"api": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "database"},
				map[string]any{"name": "cache"},
			},
		},
		"frontend": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "api"},
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// database and cache should be wave 0
	s.Equal(0, services["database"].(map[string]any)["syncWave"])
	s.Equal(0, services["cache"].(map[string]any)["syncWave"])
	// api depends on database and cache, should be wave 1
	s.Equal(1, services["api"].(map[string]any)["syncWave"])
	// frontend depends on api, should be wave 2
	s.Equal(2, services["frontend"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_UserConfiguredPreserved() {
	services := map[string]any{
		"database": map[string]any{
			"enabled": true,
		},
		"api": map[string]any{
			"enabled":  true,
			"syncWave": 5, // user-configured
			"dependsOn": []any{
				map[string]any{"name": "database"},
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// database should be wave 0
	s.Equal(0, services["database"].(map[string]any)["syncWave"])
	// api should preserve user-configured wave 5 (not calculated wave 1)
	s.Equal(5, services["api"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_UserConfiguredAsFloat64() {
	// JSON unmarshaling produces float64 for numbers
	services := map[string]any{
		"service": map[string]any{
			"enabled":  true,
			"syncWave": float64(3),
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// User-configured value should be preserved (skipped in the final update loop)
	// The syncWave remains as float64(3) since it was user-configured
	s.Equal(float64(3), services["service"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_UserConfiguredAsInt64() {
	services := map[string]any{
		"service": map[string]any{
			"enabled":  true,
			"syncWave": int64(7),
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// User-configured value should be preserved (skipped in the final update loop)
	// The syncWave remains as int64(7) since it was user-configured
	s.Equal(int64(7), services["service"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_DependencyNotInServices() {
	services := map[string]any{
		"api": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "nonexistent-service"},
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// api should be wave 0 since dependency doesn't exist
	s.Equal(0, services["api"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_InvalidDependsOnFormat() {
	services := map[string]any{
		"api": map[string]any{
			"enabled":   true,
			"dependsOn": "invalid-string-format", // should be a slice
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// Should handle gracefully and set wave 0
	s.Equal(0, services["api"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_DependsOnWithInvalidItems() {
	services := map[string]any{
		"database": map[string]any{
			"enabled": true,
		},
		"api": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				"invalid-string-item", // should be map
				map[string]any{"name": "database"},
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// api should still get wave 1 from valid database dependency
	s.Equal(1, services["api"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_DependsOnMissingName() {
	services := map[string]any{
		"api": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"namespace": "other"}, // missing "name" key
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// api should be wave 0 since no valid dependency name
	s.Equal(0, services["api"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_ServiceConfigNotMap() {
	services := map[string]any{
		"stringService": "not-a-map",
		"api": map[string]any{
			"enabled": true,
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	// api should still work
	s.Equal(0, services["api"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_ChainedDependencies() {
	// A -> B -> C -> D (chain of 4)
	services := map[string]any{
		"serviceD": map[string]any{
			"enabled": true,
		},
		"serviceC": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "serviceD"},
			},
		},
		"serviceB": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "serviceC"},
			},
		},
		"serviceA": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "serviceB"},
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	s.Equal(0, services["serviceD"].(map[string]any)["syncWave"])
	s.Equal(1, services["serviceC"].(map[string]any)["syncWave"])
	s.Equal(2, services["serviceB"].(map[string]any)["syncWave"])
	s.Equal(3, services["serviceA"].(map[string]any)["syncWave"])
}

func (s *DeploymentFuncsTestSuite) Test_calculateSyncWaves_DiamondDependency() {
	//     A
	//    / \
	//   B   C
	//    \ /
	//     D
	services := map[string]any{
		"serviceD": map[string]any{
			"enabled": true,
		},
		"serviceB": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "serviceD"},
			},
		},
		"serviceC": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "serviceD"},
			},
		},
		"serviceA": map[string]any{
			"enabled": true,
			"dependsOn": []any{
				map[string]any{"name": "serviceB"},
				map[string]any{"name": "serviceC"},
			},
		},
	}

	err := calculateSyncWaves(services)
	s.NoError(err)

	s.Equal(0, services["serviceD"].(map[string]any)["syncWave"])
	s.Equal(1, services["serviceB"].(map[string]any)["syncWave"])
	s.Equal(1, services["serviceC"].(map[string]any)["syncWave"])
	s.Equal(2, services["serviceA"].(map[string]any)["syncWave"])
}

// ---- buildRuntimeTemplateVars and buildComponentsTemplateVars tests ----

type TemplateVarsTestSuite struct {
	suite.Suite
	scheme *runtime.Scheme
}

func TestTemplateVarsTestSuite(t *testing.T) {
	suite.Run(t, new(TemplateVarsTestSuite))
}

func (s *TemplateVarsTestSuite) SetupSuite() {
	s.scheme = runtime.NewScheme()
	s.Require().NoError(clientgoscheme.AddToScheme(s.scheme))
	s.Require().NoError(pmcorev1alpha1.AddToScheme(s.scheme))
}

// newSubroutineWithServices creates a subroutine backed by CR service metadata and values Secrets.
func (s *TemplateVarsTestSuite) newSubroutineWithServices(servicesYAML string, remoteRuntime config.RemoteClusterConfig) (*DeploymentSubroutine, *pmcorev1alpha1.PlatformMesh) {
	return newSubroutineWithServices(s.T(), servicesYAML, "test-pm", "test-ns", remoteRuntime)
}

func newSubroutineWithServices(t *testing.T, servicesYAML, name, namespace string, remoteRuntime config.RemoteClusterConfig) (*DeploymentSubroutine, *pmcorev1alpha1.PlatformMesh) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	var fixture struct {
		Services map[string]any `json:"services"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(servicesYAML), &fixture))
	metadata := make(map[string]any, len(fixture.Services))
	for service, raw := range fixture.Services {
		settings, ok := raw.(map[string]any)
		if !ok {
			metadata[service] = raw
			continue
		}
		settingsCopy := make(map[string]any, len(settings))
		for key, value := range settings {
			if key != "values" {
				settingsCopy[key] = value
			}
		}
		metadata[service] = settingsCopy
	}
	var overrides struct {
		Services map[string]any `json:"services"`
	}
	overrides.Services = metadata
	raw, err := json.Marshal(overrides)
	require.NoError(t, err)
	inst := &pmcorev1alpha1.PlatformMesh{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: pmcorev1alpha1.PlatformMeshSpec{
			Values: apiextensionsv1.JSON{Raw: raw},
			OCM: &pmcorev1alpha1.OCMConfig{
				Component: &pmcorev1alpha1.ComponentConfig{Name: "platform-mesh"},
				Repo:      &pmcorev1alpha1.RepoConfig{Name: "platform-mesh"},
			},
		},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(inst).
		WithObjects(serviceValuesSecrets(t, fixture.Services, namespace)...).Build()
	operatorCfg := config.NewOperatorConfig()
	operatorCfg.RemoteRuntime = remoteRuntime
	return &DeploymentSubroutine{
		clientRuntime: fakeClient,
		clientInfra:   fakeClient,
		cfg:           &pmconfig.CommonServiceConfig{},
		cfgOperator:   &operatorCfg,
		gotemplates:   gotemplates.Resources,
	}, inst
}

// minimalServicesYAML contains no service overrides.
const minimalServicesYAML = `
services: {}
`

func (s *TemplateVarsTestSuite) Test_buildRuntimeTemplateVars_BasicMerge() {
	servicesYAML := `
services: {}
`
	sub, inst := s.newSubroutineWithServices(servicesYAML, config.RemoteClusterConfig{})

	templateVars := apiextensionsv1.JSON{Raw: []byte(`{"templateKey":"fromTemplateVars","baseDomain":"example.com"}`)}
	result, err := sub.buildRuntimeTemplateVars(context.Background(), inst, templateVars)

	s.Require().NoError(err)
	s.Equal("example.com", result["baseDomain"])
	s.Equal("fromTemplateVars", result["templateKey"])
}

func (s *TemplateVarsTestSuite) Test_buildRuntimeTemplateVars_SpecValuesOverride() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	specValues := map[string]any{"specKey": "fromSpec"}
	raw, err := json.Marshal(specValues)
	s.Require().NoError(err)
	inst.Spec.Values = apiextensionsv1.JSON{Raw: raw}

	result, err := sub.buildRuntimeTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})

	s.Require().NoError(err)
	s.Equal("fromSpec", result["specKey"])
}

func (s *TemplateVarsTestSuite) Test_buildRuntimeTemplateVars_OCMConfigMerged() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	inst.Spec.OCM = &pmcorev1alpha1.OCMConfig{
		Repo:      &pmcorev1alpha1.RepoConfig{Name: "my-repo"},
		Component: &pmcorev1alpha1.ComponentConfig{Name: "my-component"},
		ReferencePath: []pmcorev1alpha1.ReferencePathElement{
			{Name: "path-element"},
		},
	}

	result, err := sub.buildRuntimeTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})

	s.Require().NoError(err)
	ocm, ok := result["ocm"].(map[string]any)
	s.Require().True(ok, "expected ocm key in result")
	repo, ok := ocm["repo"].(map[string]any)
	s.Require().True(ok, "expected repo in ocm")
	s.Equal("my-repo", repo["name"])
	component, ok := ocm["component"].(map[string]any)
	s.Require().True(ok, "expected component in ocm")
	s.Equal("my-component", component["name"])
	refs, ok := ocm["referencePath"].([]any)
	s.Require().True(ok, "expected referencePath in ocm")
	s.Len(refs, 1)
}

func (s *TemplateVarsTestSuite) Test_buildRuntimeTemplateVars_KubeConfigDisabled() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	result, err := sub.buildRuntimeTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})

	s.Require().NoError(err)
	s.Equal(false, result["kubeConfigEnabled"])
	_, hasSecretName := result["kubeConfigSecretName"]
	s.False(hasSecretName, "kubeConfigSecretName should not be set when remote runtime disabled")
}

func (s *TemplateVarsTestSuite) Test_buildRuntimeTemplateVars_KubeConfigEnabled() {
	remoteRuntime := config.RemoteClusterConfig{
		Kubeconfig:      "/path/to/kubeconfig",
		InfraSecretName: "infra-secret",
		InfraSecretKey:  "kubeconfig",
	}
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, remoteRuntime)

	result, err := sub.buildRuntimeTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})

	s.Require().NoError(err)
	s.Equal(true, result["kubeConfigEnabled"])
	s.Equal("infra-secret", result["kubeConfigSecretName"])
	s.Equal("kubeconfig", result["kubeConfigSecretKey"])
}

func (s *TemplateVarsTestSuite) Test_buildRuntimeTemplateVars_ReleaseNamespace() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	result, err := sub.buildRuntimeTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})

	s.Require().NoError(err)
	s.Equal("test-ns", result["releaseNamespace"])
	s.Equal("test-ns", result["helmReleaseNamespace"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_BasicServices() {
	servicesYAML := `
services:
  myservice:
    enabled: true
    namespace: default
`
	sub, inst := s.newSubroutineWithServices(servicesYAML, config.RemoteClusterConfig{})

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	values, ok := result["values"].(map[string]any)
	s.Require().True(ok, "expected values key")
	services, ok := values["services"].(map[string]any)
	s.Require().True(ok, "expected services key")
	myService, ok := services["myservice"].(map[string]any)
	s.Require().True(ok, "expected myservice in services")
	s.Equal(false, myService["enabled"], "spec.values enablement is ignored when spec.services is absent")
	s.Equal("default", myService["namespace"], "deployment settings are retained")
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_ReleaseNamespace() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal("test-ns", result["releaseNamespace"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_SpecValuesServices() {
	servicesYAML := `
services:
  base:
    enabled: true
`
	sub, inst := s.newSubroutineWithServices(servicesYAML, config.RemoteClusterConfig{})
	inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{}

	specValues := map[string]any{
		"services": map[string]any{
			"override": map[string]any{"enabled": true},
		},
	}
	raw, err := json.Marshal(specValues)
	s.Require().NoError(err)
	inst.Spec.Values = apiextensionsv1.JSON{Raw: raw}

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	values, ok := result["values"].(map[string]any)
	s.Require().True(ok)
	services, ok := values["services"].(map[string]any)
	s.Require().True(ok)
	// Built-in defaults and CR overrides are both present.
	s.Contains(services, "portal")
	s.Contains(services, "override")
	s.Equal(false, services["portal"].(map[string]any)["enabled"])
	s.Equal(false, services["override"].(map[string]any)["enabled"], "spec.values enablement is ignored when spec.services is empty")
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_DeploymentTechnologyDefault() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal("fluxcd", result["deploymentTechnology"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_DeploymentTechnologyFromConfig() {
	sub, inst := s.newSubroutineWithServices("\nservices: {}\n", config.RemoteClusterConfig{})

	sub.cfgOperator.Infra.DeploymentTechnology = "ArgoCD"
	templateVars := apiextensionsv1.JSON{Raw: []byte(`{"deploymentTechnology":"fluxcd"}`)}
	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal("argocd", result["deploymentTechnology"])
	infraVars, err := sub.buildInfraTemplateVars(context.Background(), inst, templateVars, sub.cfgOperator)
	s.Require().NoError(err)
	s.Equal("argocd", infraVars["deploymentTechnology"])
	runtimeVars, err := sub.buildRuntimeTemplateVars(context.Background(), inst, templateVars)
	s.Require().NoError(err)
	s.Equal("argocd", runtimeVars["deploymentTechnology"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_DeploymentTechnologyInvalidDefaultsToFluxcd() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})

	sub.cfgOperator.Infra.DeploymentTechnology = "helm"
	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal("fluxcd", result["deploymentTechnology"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_KubeConfigEnabled() {
	remoteRuntime := config.RemoteClusterConfig{
		Kubeconfig:      "/path/to/kubeconfig",
		InfraSecretName: "infra-secret",
		InfraSecretKey:  "kubeconfig",
	}
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, remoteRuntime)

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal(true, result["kubeConfigEnabled"])
	s.Equal("infra-secret", result["kubeConfigSecretName"])
	s.Equal("kubeconfig", result["kubeConfigSecretKey"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_BaseDomainFields() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})
	inst.Spec.Exposure = &pmcorev1alpha1.ExposureConfig{
		BaseDomain: "my.domain.com",
		Port:       8443,
	}

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal("my.domain.com", result["baseDomain"])
	s.Equal("8443", result["port"])
	s.Equal("my.domain.com:8443", result["baseDomainWithPort"])
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_BaseDomainWithDefaultPort() {
	sub, inst := s.newSubroutineWithServices(minimalServicesYAML, config.RemoteClusterConfig{})
	inst.Spec.Exposure = &pmcorev1alpha1.ExposureConfig{
		BaseDomain: "my.domain.com",
	}

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)

	s.Require().NoError(err)
	s.Equal("8443", result["port"])
	// When port is 8443 (non-standard), baseDomainWithPort includes the port
	s.Equal("my.domain.com:8443", result["baseDomainWithPort"])
}

func TestBuildHelmValuesNormalizedPort(t *testing.T) {
	for _, tc := range []struct {
		name               string
		protocol           string
		port               int
		wantNormalizedPort string
	}{
		{name: "default exposure", wantNormalizedPort: ":8443"},
		{name: "http on 80", protocol: "http", port: 80},
		{name: "https on 443", protocol: "https", port: 443},
		{name: "http on 443", protocol: "http", port: 443, wantNormalizedPort: ":443"},
		{name: "https on 80", protocol: "https", port: 80, wantNormalizedPort: ":80"},
		{name: "https on 8443", protocol: "https", port: 8443, wantNormalizedPort: ":8443"},
		{name: "http on 8080", protocol: "http", port: 8080, wantNormalizedPort: ":8080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &pmcorev1alpha1.PlatformMesh{
				Spec: pmcorev1alpha1.PlatformMeshSpec{
					Exposure: &pmcorev1alpha1.ExposureConfig{Protocol: tc.protocol, Port: tc.port},
				},
			}
			values := buildHelmValues(inst, &config.OperatorConfig{})
			require.Equal(t, tc.wantNormalizedPort, values.Exposure.NormalizedPort)
		})
	}
}

func TestBuildHelmValuesGateway(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exposure config.ExposureConfig
		want     helmGatewayValues
	}{
		{
			name:     "operator defaults name the Gateway of the bundled Traefik",
			exposure: config.NewOperatorConfig().Exposure,
			want:     helmGatewayValues{Name: "traefik-gateway"},
		},
		{
			name:     "Gateway the installer brings, in another namespace",
			exposure: config.ExposureConfig{GatewayName: "shared", GatewayNamespace: "gateway-system"},
			want:     helmGatewayValues{Name: "shared", Namespace: "gateway-system"},
		},
		{
			name:     "unnamed Gateway keeps the default name",
			exposure: config.ExposureConfig{},
			want:     helmGatewayValues{Name: "traefik-gateway"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := buildHelmValues(&pmcorev1alpha1.PlatformMesh{}, &config.OperatorConfig{Exposure: tc.exposure})
			require.Equal(t, tc.want, values.Exposure.Gateway)
		})
	}
}

func TestInjectHelmValuesServiceValidation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		service any
		wantErr bool
	}{
		{name: "null service", service: nil},
		{name: "nil service map", service: map[string]any(nil)},
		{name: "missing values", service: map[string]any{}},
		{name: "null values", service: map[string]any{"values": nil}},
		{name: "invalid service", service: "invalid", wantErr: true},
		{name: "invalid external flag", service: map[string]any{"external": "invalid"}, wantErr: true},
		{name: "invalid values", service: map[string]any{"values": "invalid"}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := injectHelmValues(map[string]any{"portal": tc.service}, helmValues{}, testLogger(t))
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestInjectHelmValuesPreservesServiceSettings(t *testing.T) {
	services := map[string]any{
		"portal": map[string]any{
			"namespace": "custom-ns",
			"enabled":   false,
			"values": map[string]any{
				"replicas": float64(2),
				"exposure": map[string]any{"baseDomain": "configured.example.com", "normalizedPort": ":9443"},
				"kcp":      map[string]any{"auth": map[string]any{"enabled": true}},
			},
		},
		"external": map[string]any{"external": true, "values": map[string]any{"endpoint": "custom"}},
	}
	values := helmValues{Exposure: helmExposureValues{BaseDomain: "example.com", Port: 443}}
	resolved, err := injectHelmValues(services, values, testLogger(t))
	require.NoError(t, err)
	service := resolved["portal"].(map[string]any)
	require.Equal(t, "custom-ns", service["namespace"])
	require.Equal(t, false, service["enabled"])
	chartValues := service["values"].(map[string]any)
	require.Equal(t, float64(2), chartValues["replicas"])
	require.Equal(t, "example.com", chartValues["exposure"].(map[string]any)["baseDomain"])
	require.Equal(t, int64(443), chartValues["exposure"].(map[string]any)["port"])
	require.Equal(t, "", chartValues["exposure"].(map[string]any)["normalizedPort"])
	require.Equal(t, map[string]any{"enabled": true}, chartValues["kcp"].(map[string]any)["auth"])
	require.Equal(t, services["external"], resolved["external"])
	require.Equal(t, "configured.example.com", services["portal"].(map[string]any)["values"].(map[string]any)["exposure"].(map[string]any)["baseDomain"])
}
