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

package quickstart

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"sigs.k8s.io/yaml"
)

// TestDexValues checks that Dex can use the metadata-only kind profile.
func TestDexValues(t *testing.T) {
	// The profile file is the ConfigMap the chart renders, placeholders aside.
	manifest, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "charts", "platform-mesh-operator", "files", "kind-profile.yaml"))
	require.NoError(t, err)

	o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
	additions, err := o.dexValues(string(manifest))
	require.NoError(t, err)
	values, err := helmValues(operatorValues{PlatformMesh: additions})
	require.NoError(t, err)

	toggles, _, _ := unstructured.NestedStringSlice(values, "platformMesh", "extraFeatureToggles")
	assert.Equal(t, []string{"feature-disable-keycloak"}, toggles)

	issuer, _, _ := unstructured.NestedString(values, "platformMesh", "authentication", "oidc", "issuerURL")
	assert.Equal(t, "https://pm.127-0-0-1.sslip.io:8443/dex", issuer)

	services, _, _ := unstructured.NestedMap(values, "platformMesh", "values", "services")
	// What the operator refuses the toggle for while it is on
	// (FeatureToggleConflicts of platform-mesh-operator).
	for _, path := range [][]string{
		{"pm-keycloak-operator", "enabled"},
		{"iam-service", "enabled"},
		{"iam-ui", "enabled"},
		{"infra", "values", "keycloak", "operator", "enabled"},
	} {
		enabled, found, err := unstructured.NestedBool(services, path...)
		require.NoError(t, err)
		assert.True(t, found, path)
		assert.False(t, enabled, path)
	}

	redirects, _, _ := unstructured.NestedStringSlice(services, "infra", "values", "dex", "staticClient", "redirectURIs")
	assert.Equal(t, []string{"https://pm.127-0-0-1.sslip.io:8443/callback?storageType=none"}, redirects)

	// Kubeconfigs log in with a public client, whose tokens kcp accepts as
	// the client of the portal trusts it.
	kubectlClient, _, _ := unstructured.NestedString(values, "platformMesh", "authentication", "oidc", "kubectlClientID")
	assert.Equal(t, "kubectl", kubectlClient)
	kubectlScopes, _, _ := unstructured.NestedStringSlice(values, "platformMesh", "authentication", "oidc", "kubectlScopes")
	assert.Equal(t, []string{"email", "groups", "audience:server:client_id:platform-mesh"}, kubectlScopes)
	peers, _, _ := unstructured.NestedStringSlice(services, "infra", "values", "dex", "staticClient", "trustedPeers")
	assert.Equal(t, []string{"kubectl"}, peers)
	extraClients, _, _ := unstructured.NestedSlice(services, "infra", "values", "dex", "extraStaticClients")
	assert.Equal(t, []any{map[string]any{"id": "kubectl", "name": "kubectl", "public": true}}, extraClients)

	// All organizations share Dex: a token is accepted in one only with its
	// group, and the static users have the groups of dexOrgs.
	prefix, _, _ := unstructured.NestedString(values, "platformMesh", "authentication", "oidc", "organizationGroupPrefix")
	assert.Equal(t, "org:", prefix)
	users, _, _ := unstructured.NestedSlice(services, "infra", "values", "dex", "staticPasswords")
	groups := map[string]any{}
	for _, user := range users {
		user := user.(map[string]any)
		groups[user["email"].(string)] = user["groups"]
	}
	assert.Equal(t, map[string]any{
		"admin@portal.localhost":  []any{"platform-mesh:admins", "org:alpha", "org:beta"},
		"dev@portal.localhost":    []any{"platform-mesh:developers", "org:alpha"},
		"viewer@portal.localhost": []any{"platform-mesh:viewers", "org:beta"},
	}, groups)
	assert.Equal(t, []string{"alpha", "beta"}, DexOrganizations())

	// The environment of the profile is kept, and the client of Dex added.
	env, _, _ := unstructured.NestedSlice(services, "portal", "values", "extraEnvVars")
	names := map[string]any{}
	for _, e := range env {
		e := e.(map[string]any)
		names[e["name"].(string)] = e["value"]
	}
	profileEnv, err := portalEnvOf(string(manifest))
	require.NoError(t, err)
	for _, entry := range profileEnv {
		assert.Equal(t, entry["value"], names[entry["name"].(string)])
	}
	assert.Equal(t, "platform-mesh", names["OIDC_STATIC_CLIENT_ID"])
	assert.Equal(t, dexScope, names["OIDC_SCOPE"])
	assert.Equal(t, "true", names["OIDC_CALLBACK_ON_BASE_DOMAIN"])
	assert.Len(t, env, len(profileEnv)+4)
}

func TestValidateIDP(t *testing.T) {
	for idp, valid := range map[string]bool{"": true, IDPDex: true, IDPKeycloak: true, "okta": false} {
		o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
		o.IDP = idp
		require.NoError(t, o.Complete(nil, nil))
		if valid {
			assert.NoError(t, o.Validate(), idp)
		} else {
			assert.Error(t, o.Validate(), idp)
		}
	}
}

// The shipped profile no longer provides Node CA trust, but custom profiles
// and older release profiles can still supply environment entries.
func TestDexValuesPreservesPortalEnvironment(t *testing.T) {
	manifest := `apiVersion: v1
kind: ConfigMap
metadata:
  name: platform-mesh-profile
data:
  profile.yaml: |
    components:
      services:
        portal:
          values:
            extraEnvVars:
            - name: NODE_EXTRA_CA_CERTS
              value: /custom/ca.crt
            - name: ENVIRONMENT
              value: custom
`
	o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
	additions, err := o.dexValues(manifest)
	require.NoError(t, err)
	values, err := helmValues(operatorValues{PlatformMesh: additions})
	require.NoError(t, err)
	env, found, err := unstructured.NestedSlice(values, "platformMesh", "values", "services", "portal", "values", "extraEnvVars")
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, env, 6)
	assert.Equal(t, map[string]any{"name": "NODE_EXTRA_CA_CERTS", "value": "/custom/ca.crt"}, env[0])
	assert.Equal(t, map[string]any{"name": "ENVIRONMENT", "value": "custom"}, env[1])

	// A profile with no extra environment still gets the four Dex entries.
	cm, err := profileOf(manifest)
	require.NoError(t, err)
	cm.Data[profileKey] = "components: {services: {portal: {values: {}}}}"
	emptyManifest, err := yaml.Marshal(cm)
	require.NoError(t, err)
	additions, err = o.dexValues(string(emptyManifest))
	require.NoError(t, err)
	values, err = helmValues(operatorValues{PlatformMesh: additions})
	require.NoError(t, err)
	env, found, err = unstructured.NestedSlice(values, "platformMesh", "values", "services", "portal", "values", "extraEnvVars")
	require.NoError(t, err)
	require.True(t, found)
	assert.Len(t, env, 4)
}

func TestDexValuesPreservesPortalSecretEnvironment(t *testing.T) {
	portal := "extraEnvVars:\n- name: ENVIRONMENT\n  value: custom\n- name: NODE_EXTRA_CA_CERTS\n  value: /custom/ca.crt\n"
	for _, storage := range []string{"stringData", "data"} {
		t.Run(storage, func(t *testing.T) {
			secret := corev1.Secret{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
				ObjectMeta: metav1.ObjectMeta{Name: "values-portal"},
			}
			if storage == "stringData" {
				secret.StringData = map[string]string{"values.yaml": portal}
			} else {
				secret.Data = map[string][]byte{"values.yaml": []byte(portal)}
			}
			manifest, err := yaml.Marshal(secret)
			require.NoError(t, err)
			o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
			additions, err := o.dexValues(string(manifest))
			require.NoError(t, err)
			values, err := helmValues(operatorValues{PlatformMesh: additions})
			require.NoError(t, err)
			env, found, err := unstructured.NestedSlice(values, "platformMesh", "values", "services", "portal", "values", "extraEnvVars")
			require.NoError(t, err)
			require.True(t, found)
			require.Len(t, env, 6)
			assert.Equal(t, map[string]any{"name": "ENVIRONMENT", "value": "custom"}, env[0])
			assert.Equal(t, map[string]any{"name": "NODE_EXTRA_CA_CERTS", "value": "/custom/ca.crt"}, env[1])
		})
	}
}

func TestPortalEnvConfigurationSecret(t *testing.T) {
	for _, test := range []struct {
		name string
		data map[string]string
		err  string
	}{
		{name: "empty mapping", data: map[string]string{"values.yaml": "{}"}},
		{name: "missing key", err: "secret values-portal has no values.yaml"},
		{name: "malformed YAML", data: map[string]string{"values.yaml": "extraEnvVars: ["}, err: "values.yaml of Secret values-portal"},
		{name: "list payload", data: map[string]string{"values.yaml": "[]"}, err: "values.yaml of Secret values-portal"},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest, err := yaml.Marshal(corev1.Secret{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
				ObjectMeta: metav1.ObjectMeta{Name: "values-portal"},
				StringData: test.data,
			})
			require.NoError(t, err)
			env, err := portalEnvOf(string(manifest))
			if test.err != "" {
				require.ErrorContains(t, err, test.err)
				return
			}
			require.NoError(t, err)
			assert.Empty(t, env)
		})
	}
}

// TestWithServiceValues checks local defaults and that ServiceValues take
// precedence while preserving other values quickstart sets itself.
func TestWithServiceValues(t *testing.T) {
	o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
	defaults, err := o.withServiceValues(operatorValues{})
	require.NoError(t, err)
	defaultValues, err := helmValues(defaults)
	require.NoError(t, err)
	instances, found, err := unstructured.NestedFieldNoCopy(defaultValues, "platformMesh", "values", "services", "infra", "values", "cnpg", "cluster", "instances")
	require.NoError(t, err)
	require.True(t, found)
	assert.EqualValues(t, 1, instances)

	o.ServiceValues = map[string]map[string]any{
		"infra": {
			"kcp":  map[string]any{"cacheServer": map[string]any{"replicas": 1}},
			"dex":  map[string]any{"enabled": false},
			"cnpg": map[string]any{"cluster": map[string]any{"instances": 3}},
		},
		"gateway": {"resources": map[string]any{"requests": map[string]any{"cpu": "50m"}}},
	}
	o.ServiceDependsOn = map[string][]string{"infra": {"kcp-operator"}}

	set := operatorValues{PlatformMesh: &platformMeshValues{Values: &platformMeshSpecValues{Services: map[string]serviceValues{
		"infra": {Values: infraValues{Dex: dexValues{Enabled: true, Issuer: "https://dex"}}},
	}}}}
	for name, in := range map[string]operatorValues{"over quickstart's": set, "alone": {}} {
		t.Run(name, func(t *testing.T) {
			out, err := o.withServiceValues(in)
			require.NoError(t, err)
			values, err := helmValues(out)
			require.NoError(t, err)
			services, _, _ := unstructured.NestedMap(values, "platformMesh", "values", "services")

			instances, _, _ := unstructured.NestedFieldNoCopy(services, "infra", "values", "cnpg", "cluster", "instances")
			assert.EqualValues(t, 3, instances)
			replicas, _, _ := unstructured.NestedFieldNoCopy(services, "infra", "values", "kcp", "cacheServer", "replicas")
			assert.EqualValues(t, 1, replicas)
			cpu, _, _ := unstructured.NestedString(services, "gateway", "values", "resources", "requests", "cpu")
			assert.Equal(t, "50m", cpu)
			dependsOn, _, _ := unstructured.NestedSlice(services, "infra", "dependsOn")
			assert.Equal(t, []any{map[string]any{"name": "kcp-operator"}}, dependsOn)
			dex, _, _ := unstructured.NestedBool(services, "infra", "values", "dex", "enabled")
			assert.False(t, dex)
			if in.PlatformMesh != nil {
				issuer, _, _ := unstructured.NestedString(services, "infra", "values", "dex", "issuer")
				assert.Equal(t, "https://dex", issuer)
			}
		})
	}
}
