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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func Test_injectInfraFeatureOverrides(t *testing.T) {
	inst := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{
		Authorization:  &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube},
		FeatureToggles: []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}},
	}}
	for _, tc := range []struct {
		name    string
		service map[string]any
	}{
		{name: "missing values", service: map[string]any{"enabled": true}},
		{name: "disabled service", service: map[string]any{"enabled": false}},
		{name: "skipped release", service: map[string]any{"enabled": true, "skipHelmRelease": true}},
		{name: "missing enabled flag", service: map[string]any{}},
		{name: "null values", service: map[string]any{"enabled": true, "values": nil}},
		{name: "external chart", service: map[string]any{"enabled": true, "external": true}},
		{name: "null parent", service: map[string]any{"enabled": true, "values": map[string]any{"kcp": nil}}},
		{name: "nil map parent", service: map[string]any{"enabled": true, "values": map[string]any{"kcp": map[string]any(nil)}}},
		{name: "null flag", service: map[string]any{"enabled": true, "values": map[string]any{
			"kcp": map[string]any{"webhook": map[string]any{"enabled": nil}},
		}}},
		{name: "explicit false and sibling settings", service: map[string]any{"enabled": true, "values": map[string]any{
			"kcp":      map[string]any{"webhook": map[string]any{"enabled": false, "port": int64(9443)}},
			"keycloak": map[string]any{"operator": map[string]any{"enabled": false, "instances": int64(2)}},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			services := map[string]any{
				"infra":       tc.service,
				"iam-service": map[string]any{},
				"portal":      map[string]any{"enabled": true, "values": map[string]any{"environment": "custom"}},
			}
			beforeValidation := runtime.DeepCopyJSON(services)
			conflicts := featureToggleConflicts(inst, services)
			require.Empty(t, conflicts)
			assert.Equal(t, beforeValidation, services, "validation must not change values")
			services, err := injectInfraFeatureOverrides(services, buildInfraFeatureOverrides(inst), testLogger(t))
			require.NoError(t, err)
			infra := services["infra"].(map[string]any)
			assert.Equal(t, tc.service["enabled"], infra["enabled"], "injection must preserve service enablement")
			assert.Equal(t, tc.service["skipHelmRelease"], infra["skipHelmRelease"], "injection must preserve release skipping")
			for _, path := range [][]string{
				{"infra", "values", "kcp", "webhook", "enabled"},
				{"infra", "values", "keycloak", "operator", "enabled"},
			} {
				enabled, found, err := unstructured.NestedBool(services, path...)
				require.NoError(t, err)
				require.True(t, found, path)
				assert.False(t, enabled, path)
			}
			assert.NotContains(t, services, "iam-ui", "absent services must not be created")
			assert.Equal(t, map[string]any{}, services["iam-service"], "service enablement is not injected")
			assert.Equal(t, map[string]any{"enabled": true, "values": map[string]any{"environment": "custom"}}, services["portal"])
			if tc.name == "explicit false and sibling settings" {
				port, _, err := unstructured.NestedInt64(services, "infra", "values", "kcp", "webhook", "port")
				require.NoError(t, err)
				assert.Equal(t, int64(9443), port)
				instances, _, err := unstructured.NestedInt64(services, "infra", "values", "keycloak", "operator", "instances")
				require.NoError(t, err)
				assert.Equal(t, int64(2), instances)
			}
			before := runtime.DeepCopyJSON(services)
			services, err = injectInfraFeatureOverrides(services, buildInfraFeatureOverrides(inst), testLogger(t))
			require.NoError(t, err)
			assert.Equal(t, before, services, "injection must be idempotent")
		})
	}
}

func Test_injectInfraFeatureOverrides_AbsentInfra(t *testing.T) {
	inst := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{
		Authorization: &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube},
	}}
	for _, services := range []map[string]any{
		nil,
		{},
		{"infra": nil},
		{"infra": map[string]any(nil)},
	} {
		before := runtime.DeepCopyJSON(services)
		resolved, err := injectInfraFeatureOverrides(services, buildInfraFeatureOverrides(inst), testLogger(t))
		require.NoError(t, err)
		assert.Equal(t, before, services, "injection must not mutate its input")
		enabled, found, err := unstructured.NestedBool(resolved, "infra", "values", "kcp", "webhook", "enabled")
		require.NoError(t, err)
		require.True(t, found)
		assert.False(t, enabled)
		assert.NotContains(t, resolved["infra"], "enabled", "adding overrides must not enable an infra release")
	}
}

func Test_injectInfraFeatureOverrides_ActiveToggles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		toggles  []pmcorev1alpha1.FeatureToggle
		kube     bool
		keycloak bool
	}{
		{name: "no toggles"},
		{name: "kube only", kube: true},
		{name: "Keycloak only", toggles: []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}}, keycloak: true},
		{name: "kube and no Keycloak", toggles: []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}}, kube: true, keycloak: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{FeatureToggles: tc.toggles}}
			if tc.kube {
				inst.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube}
			}
			services := map[string]any{
				"infra": map[string]any{"enabled": true, "values": map[string]any{"environment": "custom"}},
			}
			before := runtime.DeepCopyJSON(services)
			resolved, err := injectInfraFeatureOverrides(services, buildInfraFeatureOverrides(inst), testLogger(t))
			require.NoError(t, err)
			assert.Equal(t, before, services, "injection must not mutate its input")
			for _, flag := range []struct {
				path []string
				want bool
			}{
				{path: []string{"infra", "values", "kcp", "webhook", "enabled"}, want: tc.kube},
				{path: []string{"infra", "values", "keycloak", "operator", "enabled"}, want: tc.keycloak},
			} {
				enabled, found, err := unstructured.NestedBool(resolved, flag.path...)
				require.NoError(t, err)
				assert.Equal(t, flag.want, found, flag.path)
				assert.False(t, enabled, flag.path)
			}
			if len(tc.toggles) == 0 && !tc.kube {
				assert.Equal(t, before, resolved, "without toggles Helm defaults remain in control")
			}
		})
	}
}

func Test_buildComponentsTemplateVars_InjectsFeatureHelmValues(t *testing.T) {
	const profile = `
infra: {}
components:
  services:
    infra:
      values: {}
`
	for _, tc := range []struct {
		name          string
		override      string
		disabledInfra bool
	}{
		{name: "missing flags"},
		{name: "explicit false", override: `{"services":{"infra":{"values":{"kcp":{"webhook":{"enabled":false}}}}}}`},
		{name: "explicit true", override: `{"services":{"infra":{"values":{"kcp":{"webhook":{"enabled":true}}}}}}`},
		{name: "force off even for disabled infra", override: `{"services":{"infra":{"values":{"kcp":{"webhook":{"enabled":true}}}}}}`, disabledInfra: true},
		{name: "replace a string flag", override: `{"services":{"infra":{"values":{"kcp":{"webhook":{"enabled":"false"}}}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sub, inst := newSubroutineForProfile(t, profile, platformMeshNamespace)
			inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{
				Infra: &pmcorev1alpha1.ServiceConfiguration{Enabled: !tc.disabledInfra},
			}
			inst.Spec.FeatureToggles = []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}}
			inst.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube}
			inst.Spec.Values.Raw = []byte(tc.override)
			vars, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
			require.NoError(t, err)
			for _, path := range [][]string{
				{"values", "services", "infra", "values", "kcp", "webhook", "enabled"},
				{"values", "services", "infra", "values", "keycloak", "operator", "enabled"},
			} {
				enabled, found, err := unstructured.NestedBool(vars, path...)
				require.NoError(t, err)
				require.True(t, found, path)
				assert.False(t, enabled, path)
			}
		})
	}
}

func TestRetiredOpenFGAToggleRefusesReconciliation(t *testing.T) {
	inst := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{
		FeatureToggles: []pmcorev1alpha1.FeatureToggle{{Name: "feature-disable-openfga"}},
	}}
	_, err := (&DeploymentSubroutine{}).Process(t.Context(), inst)
	require.ErrorContains(t, err, "replaced by spec.authorization.backend: kube")
	_, err = (&KcpsetupSubroutine{}).Process(t.Context(), inst)
	require.ErrorContains(t, err, "replaced by spec.authorization.backend: kube")
}

func TestKubeBackendDisablesOpenFGAServices(t *testing.T) {
	const profile = `
infra: {}
components:
  services:
    openfga: {}
    pm-openfga-operator: {}
    pm-openfga-authz-webhook: {}
    iam-service: {}
    iam-ui: {}
`
	for _, backend := range []pmauthorization.Backend{pmauthorization.BackendKube, pmauthorization.BackendOpenFGA} {
		t.Run(string(backend), func(t *testing.T) {
			sub, inst := newSubroutineForProfile(t, profile, platformMeshNamespace)
			inst.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: backend}
			on := &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
			inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{OpenFGA: on, PMOpenFGAOperator: on, PMOpenFGAAuthzWebhook: on, IAMService: on, IAMUI: on}
			vars, _, err := sub.buildComponentsTemplateVars(t.Context(), inst, apiextensionsv1.JSON{})
			require.NoError(t, err)
			for _, name := range []string{"openfga", "pm-openfga-operator", "pm-openfga-authz-webhook", "iam-service", "iam-ui"} {
				enabled, found, err := unstructured.NestedBool(vars, "values", "services", name, "enabled")
				require.NoError(t, err)
				require.True(t, found, name)
				assert.Equal(t, backend == pmauthorization.BackendOpenFGA || name == "iam-service" || name == "iam-ui", enabled, name)
			}
		})
	}
}
