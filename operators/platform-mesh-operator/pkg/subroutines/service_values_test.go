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
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

// Test profile fixtures also seed values Secrets with their child-chart settings.
func serviceValuesSecretsFromProfile(t *testing.T, profileYAML, namespace string) []ctrlruntimeclient.Object {
	t.Helper()
	var profile map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(profileYAML), &profile))
	components, _ := profile["components"].(map[string]any)
	services, _ := components["services"].(map[string]any)
	objects := make([]ctrlruntimeclient.Object, 0, len(services))
	for name, raw := range services {
		service, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		values, ok := service["values"]
		if !ok {
			continue
		}
		payload, err := yaml.Marshal(values)
		require.NoError(t, err)
		objects = append(objects, serviceValuesTestSecret(namespace, name, string(payload)))
	}
	return objects
}

func serviceValuesTestSecret(namespace, service, payload string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: serviceValuesSecretPrefix + service, Labels: map[string]string{ServiceValuesSecretLabel: "true"}},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{serviceValuesSecretKey: []byte(payload)},
	}
}

func putServiceValues(t *testing.T, sub *DeploymentSubroutine, namespace, service, payload string) {
	t.Helper()
	secret := serviceValuesTestSecret(namespace, service, payload)
	existing := &corev1.Secret{}
	key := ctrlruntimeclient.ObjectKeyFromObject(secret)
	if err := sub.clientRuntime.Get(context.Background(), key, existing); err == nil {
		existing.Data = secret.Data
		require.NoError(t, sub.clientRuntime.Update(context.Background(), existing))
	} else {
		require.True(t, ctrlruntimeclient.IgnoreNotFound(err) == nil)
		require.NoError(t, sub.clientRuntime.Create(context.Background(), secret))
	}
}

func TestGetServiceValues(t *testing.T) {
	for _, tc := range []struct {
		name    string
		secret  *corev1.Secret
		want    map[string]any
		wantErr bool
	}{
		{name: "missing uses empty values", want: map[string]any{}},
		{name: "empty mapping", secret: serviceValuesTestSecret("runtime", "openfga", "{}"), want: map[string]any{}},
		{name: "nested typed values", secret: serviceValuesTestSecret("runtime", "openfga", "enabled: true\nreplicas: 2\nnested:\n  items: [first, second]\n"), want: map[string]any{"enabled": true, "replicas": float64(2), "nested": map[string]any{"items": []any{"first", "second"}}}},
		{name: "missing key", secret: &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "runtime", Name: "values-openfga", Labels: map[string]string{ServiceValuesSecretLabel: "true"}}}, wantErr: true},
		{name: "empty document", secret: serviceValuesTestSecret("runtime", "openfga", ""), wantErr: true},
		{name: "null", secret: serviceValuesTestSecret("runtime", "openfga", "null"), wantErr: true},
		{name: "scalar", secret: serviceValuesTestSecret("runtime", "openfga", "sensitive-test-payload"), wantErr: true},
		{name: "false", secret: serviceValuesTestSecret("runtime", "openfga", "false"), wantErr: true},
		{name: "list", secret: serviceValuesTestSecret("runtime", "openfga", "[sensitive-test-payload]"), wantErr: true},
		{name: "malformed YAML", secret: serviceValuesTestSecret("runtime", "openfga", "key: [sensitive-test-payload"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builder := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme)
			if tc.secret != nil {
				builder.WithObjects(tc.secret)
			}
			sub := &DeploymentSubroutine{clientRuntime: builder.Build()}
			values, err := sub.getServiceValues(context.Background(), "runtime", "openfga")
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "runtime/values-openfga")
				assert.Contains(t, err.Error(), serviceValuesSecretKey)
				assert.NotContains(t, err.Error(), "sensitive-test-payload")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, values)
		})
	}
}

func TestGetServiceValuesIgnoresUnmarkedSecrets(t *testing.T) {
	for _, label := range []string{"", "false", "other"} {
		t.Run("label="+label, func(t *testing.T) {
			secret := serviceValuesTestSecret("runtime", "openfga", "invalid: [")
			secret.Labels = nil
			if label != "" {
				secret.Labels = map[string]string{ServiceValuesSecretLabel: label}
			}
			sub := &DeploymentSubroutine{clientRuntime: fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(secret).Build()}
			values, err := sub.getServiceValues(context.Background(), "runtime", "openfga")
			require.NoError(t, err)
			assert.Empty(t, values)
		})
	}
}

func TestServiceValuesMergeOverridesAndRuntimeTemplates(t *testing.T) {
	sub, inst := newSubroutineWithProfile(t, minimalProfileYAML, "platform-mesh", "runtime", config.RemoteClusterConfig{})
	inst.Spec.Exposure = &pmcorev1alpha1.ExposureConfig{BaseDomain: "example.test", Port: 443, Protocol: "https"}
	sub.cfgOperator.Exposure.GatewayServiceClusterIP = "10.96.188.4"
	putServiceValues(t, sub, inst.Namespace, "openfga", `nested:
  retained: true
  override: secret
items: [first, second]
domain: '{{ .baseDomain }}'
wrapped: '{{ .Values.baseDomain }}'
alias: '{{ .gatewayServiceClusterIP }}'
literal: '{{ invalid intentional template }}'
`)
	putServiceValues(t, sub, inst.Namespace, "custom-service", "fromSecret: true\nnested:\n  base: true\n")
	raw, err := json.Marshal(map[string]any{"services": map[string]any{
		"openfga":        map[string]any{"values": map[string]any{"nested": map[string]any{"override": "cr"}, "items": []any{"replacement"}}},
		"custom-service": map[string]any{"values": map[string]any{"nested": map[string]any{"override": true}}},
	}})
	require.NoError(t, err)
	inst.Spec.Values.Raw = raw
	services := servicesOf(t, sub, inst)
	values := services["openfga"].(map[string]any)["values"].(map[string]any)
	assert.Equal(t, map[string]any{"retained": true, "override": "cr"}, values["nested"])
	assert.Equal(t, []any{"replacement"}, values["items"])
	assert.Equal(t, "example.test", values["domain"])
	assert.Equal(t, "example.test", values["wrapped"])
	assert.Equal(t, "10.96.188.4", values["alias"])
	assert.Equal(t, "{{ invalid intentional template }}", values["literal"])
	assert.NotContains(t, values, "exposure", "external OpenFGA receives no first-party exposure injection")
	custom := services["custom-service"].(map[string]any)["values"].(map[string]any)
	assert.Equal(t, true, custom["fromSecret"])
	assert.Equal(t, map[string]any{"base": true, "override": true}, custom["nested"])
}

func TestServiceValuesRuntimeNamespaceAndDeploymentOutputs(t *testing.T) {
	for _, tech := range []string{deploymentTechFluxCD, deploymentTechArgoCD} {
		t.Run(tech, func(t *testing.T) {
			sub, inst := newSubroutineWithProfile(t, "infra: {}\ncomponents:\n  deploymentNamespace: deployments\n  services: {}\n", "platform-mesh", "runtime", config.RemoteClusterConfig{})
			sub.cfgOperator.Infra.DeploymentTechnology = tech
			sub.clientInfra = fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(serviceValuesTestSecret("runtime", "openfga", "source: wrong-cluster\n")).Build()
			putServiceValues(t, sub, "deployments", "openfga", "source: wrong-namespace\n")
			putServiceValues(t, sub, inst.Namespace, "openfga", "source: runtime\nreplicaCount: 2\nenabled: true\n")
			inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{OpenFGA: &pmcorev1alpha1.ServiceConfiguration{Enabled: true}}
			for _, replicas := range []int{2, 3} {
				vars, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
				require.NoError(t, err)
				file := "components/infra/helmreleases.yaml"
				if tech == deploymentTechArgoCD {
					file = "components/infra/applications.yaml"
				}
				objects, err := sub.renderTemplateFile(file, vars, testLogger(t))
				require.NoError(t, err)
				require.Len(t, objects, 1)
				assert.Equal(t, "deployments", objects[0].GetNamespace())
				var values map[string]any
				if tech == deploymentTechFluxCD {
					values, _, err = unstructured.NestedMap(objects[0].Object, "spec", "values")
					require.NoError(t, err)
				} else {
					payload, _, err := unstructured.NestedString(objects[0].Object, "spec", "source", "helm", "values")
					require.NoError(t, err)
					require.NoError(t, yaml.Unmarshal([]byte(payload), &values))
				}
				assert.Equal(t, "runtime", values["source"])
				assert.Equal(t, float64(replicas), values["replicaCount"])
				assert.Equal(t, true, values["enabled"])
				putServiceValues(t, sub, inst.Namespace, "openfga", "source: runtime\nreplicaCount: 3\nenabled: true\n")
			}
		})
	}
}

func TestDisabledInfraUsesSecretValuesForCredentials(t *testing.T) {
	sub, inst := newSubroutineWithProfile(t, minimalProfileYAML, "platform-mesh", "runtime", config.RemoteClusterConfig{})
	inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{Infra: &pmcorev1alpha1.ServiceConfiguration{Enabled: false}}
	putServiceValues(t, sub, inst.Namespace, "infra", "cnpg:\n  enabled: true\nkeycloak:\n  operator:\n    enabled: true\n")
	vars, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
	require.NoError(t, err)
	require.NoError(t, sub.ensureInfraCredentials(context.Background(), inst, vars))
	originals := map[string]map[string][]byte{}
	for _, name := range []string{"cnpg-keycloak-user", "cnpg-openfga-user", "keycloak-admin"} {
		secret := &corev1.Secret{}
		require.NoError(t, sub.clientRuntime.Get(context.Background(), types.NamespacedName{Namespace: inst.Namespace, Name: name}, secret))
		originals[name] = secret.DeepCopy().Data
	}
	putServiceValues(t, sub, inst.Namespace, "infra", "cnpg:\n  enabled: false\nkeycloak:\n  operator:\n    enabled: false\n")
	vars, _, err = sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
	require.NoError(t, err)
	require.NoError(t, sub.ensureInfraCredentials(context.Background(), inst, vars))
	for name, data := range originals {
		secret := &corev1.Secret{}
		require.NoError(t, sub.clientRuntime.Get(context.Background(), types.NamespacedName{Namespace: inst.Namespace, Name: name}, secret))
		assert.True(t, reflect.DeepEqual(data, secret.Data), "existing credential data must be preserved")
	}
	secret := &corev1.Secret{}
	require.NoError(t, sub.clientRuntime.Get(context.Background(), types.NamespacedName{Namespace: inst.Namespace, Name: "values-infra"}, secret))
	assert.NotContains(t, secret.Annotations, helmResourcePolicyAnnotation)
}

func TestDisabledInfraBackendsDoNotGenerateCredentials(t *testing.T) {
	sub, inst := newSubroutineWithProfile(t, minimalProfileYAML, "platform-mesh", "runtime", config.RemoteClusterConfig{})
	putServiceValues(t, sub, inst.Namespace, "infra", "cnpg:\n  enabled: false\nkeycloak:\n  operator:\n    enabled: false\n")
	vars, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
	require.NoError(t, err)
	require.NoError(t, sub.ensureInfraCredentials(context.Background(), inst, vars))
	secrets := &corev1.SecretList{}
	require.NoError(t, sub.clientRuntime.List(context.Background(), secrets))
	require.Len(t, secrets.Items, 1, "disabled backends must not provision credential Secrets")
	assert.Equal(t, "values-infra", secrets.Items[0].Name)
}
