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
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"
)

func TestComponentValuesStayOutsidePlatformMesh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openfga.yaml")
	require.NoError(t, os.WriteFile(path, []byte("replicaCount: 2\nextraVolumes: []\n"), 0600))
	o := &Options{ComponentValuesFiles: map[string]string{"openfga": path}, ServiceDependsOn: map[string][]string{"openfga": {"infra"}}}
	result, err := o.withServiceValues(operatorValues{ComponentValues: map[string]map[string]any{}})
	require.NoError(t, err)
	assert.EqualValues(t, 2, result.ComponentValues["openfga"]["replicaCount"])
	assert.Equal(t, []any{}, result.ComponentValues["openfga"]["extraVolumes"])
	service := result.PlatformMesh.Values.Services["openfga"]
	assert.Nil(t, service.Values)
	assert.Equal(t, []dependencyValues{{Name: "infra"}}, service.DependsOn)
	chartValues, err := helmValues(result)
	require.NoError(t, err)
	assert.NotContains(t, chartValues, "componentValues")
}

func TestQuickstartBuildsComponentMaps(t *testing.T) {
	bundled := corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: "openfga-values-override", Namespace: namespace},
		Data: map[string]string{componentValuesKey: `replicaCount: 1
checkQueryCache:
  enabled: true
extraVolumes:
  - name: bundled-volume
datastore:
  engine: postgres
`},
	}
	values, err := withComponentValues(operatorValues{}, []corev1.ConfigMap{bundled})
	require.NoError(t, err)
	o := &Options{ServiceValues: map[string]map[string]any{
		"openfga": {
			"replicaCount":    2,
			"checkQueryCache": map[string]any{"enabled": false},
			"extraVolumes":    []any{},
		},
		"custom-addon": {"replicaCount": 3},
		"kcp-operator": {},
	}}
	values, err = o.withServiceValues(values)
	require.NoError(t, err)
	kube := fake.NewClientset()
	require.NoError(t, createComponentValues(context.Background(), kube, values.ComponentValues))
	created, err := kube.CoreV1().ConfigMaps(namespace).List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, created.Items, 3, "one map per nonempty component")
	for _, cm := range created.Items {
		assert.Equal(t, "Enabled", cm.Labels["reconcile.fluxcd.io/watch"])
		var values map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(cm.Data[componentValuesKey]), &values))
		switch cm.Name {
		case "openfga-values-override":
			assert.EqualValues(t, 2, values["replicaCount"])
			assert.Equal(t, map[string]any{"enabled": false}, values["checkQueryCache"])
			assert.Equal(t, []any{}, values["extraVolumes"])
			assert.Equal(t, map[string]any{"engine": "postgres"}, values["datastore"])
		case "custom-addon-values-override":
			assert.EqualValues(t, 3, values["replicaCount"])
		case "infra-values-override":
			cnpg := values["cnpg"].(map[string]any)
			assert.EqualValues(t, 1, cnpg["cluster"].(map[string]any)["instances"])
		default:
			t.Errorf("unexpected ConfigMap %s", cm.Name)
		}
	}
}

func TestComponentValuesKeepQuickstartDatabaseDefault(t *testing.T) {
	for _, tc := range []struct {
		name              string
		bundled, explicit int
		want              int
	}{
		{name: "fresh install", want: 1},
		{name: "quickstart default overrides bundled count", bundled: 3, want: 1},
		{name: "explicit override", bundled: 3, explicit: 2, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := operatorValues{ComponentValues: map[string]map[string]any{}}
			o := &Options{ServiceValues: map[string]map[string]any{}}
			for _, input := range []struct {
				instances int
				target    map[string]map[string]any
			}{{tc.bundled, values.ComponentValues}, {tc.explicit, o.ServiceValues}} {
				if input.instances == 0 {
					continue
				}
				payload, err := helmValues(InfraOverrides{CNPG: cnpgValues{Cluster: cnpgClusterValues{Instances: input.instances}}})
				require.NoError(t, err)
				input.target["infra"] = payload
			}
			result, err := o.withServiceValues(values)
			require.NoError(t, err)
			cnpg := result.ComponentValues["infra"]["cnpg"].(map[string]any)
			assert.EqualValues(t, tc.want, cnpg["cluster"].(map[string]any)["instances"])
			assert.Nil(t, result.PlatformMesh, "ordinary values stay outside the PM resource")
		})
	}
}

func TestKindHostAliasesPreparedBeforeComponentOverrides(t *testing.T) {
	for _, tc := range []struct {
		name     string
		content  string
		generate bool
	}{
		{name: "new kind setup", content: "hostAliases: {enabled: true, entries: []}", generate: true},
		{name: "disabled", content: "hostAliases: {enabled: false, entries: []}"},
		{name: "unrelated component", content: "replicaCount: 2"},
		{name: "supplied entries", content: "hostAliases: {enabled: true, entries: [{ip: 192.0.2.1, hostnames: [custom.example]}]}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cm := corev1.ConfigMap{
				TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
				ObjectMeta: metav1.ObjectMeta{Name: "custom-component-values-override"},
				Data:       map[string]string{componentValuesKey: tc.content},
			}
			values := operatorValues{Gateway: gatewayValues{BaseDomain: "portal.localhost", ClusterIP: "10.96.188.4"}}
			result, err := withComponentValues(values, []corev1.ConfigMap{cm})
			require.NoError(t, err)
			if !tc.generate {
				var expected map[string]any
				require.NoError(t, yaml.Unmarshal([]byte(cm.Data[componentValuesKey]), &expected))
				assert.Equal(t, expected, result.ComponentValues["custom-component"])
				return
			}
			raw, err := yaml.Marshal(result.ComponentValues["custom-component"])
			require.NoError(t, err)
			var payload componentHostAliases
			require.NoError(t, yaml.Unmarshal(raw, &payload))
			assert.Equal(t, []corev1.HostAlias{{IP: "10.96.188.4", Hostnames: []string{"portal.localhost", "kcp.api.portal.localhost", "root.kcp.portal.localhost"}}}, payload.HostAliases.Entries)
			// Explicit user values are merged after the generated kind defaults.
			o := &Options{ServiceValues: map[string]map[string]any{"custom-component": {"hostAliases": map[string]any{"entries": []any{}}}}}
			result, err = o.withServiceValues(result)
			require.NoError(t, err)
			assert.Empty(t, result.ComponentValues["custom-component"]["hostAliases"].(map[string]any)["entries"])
		})
	}
}

func TestComponentMapBootstrapLeavesExistingMap(t *testing.T) {
	existing := corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "openfga-values-override", Namespace: namespace}, Data: map[string]string{componentValuesKey: "replicaCount: 3\nextraVolumes: []\n", "other": "preserve"}}
	kube := fake.NewClientset(&existing)
	require.NoError(t, createComponentValues(context.Background(), kube, map[string]map[string]any{
		"openfga": {"replicaCount": 1},
	}))
	current, err := kube.CoreV1().ConfigMaps(namespace).Get(context.Background(), existing.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, existing.Data, current.Data)
}

func TestComponentValuesRejectMalformedYAML(t *testing.T) {
	for _, content := range []string{"- item", "replicaCount: [", "replicaCount: 1\nreplicaCount: 2"} {
		_, err := withComponentValues(operatorValues{}, []corev1.ConfigMap{{Data: map[string]string{componentValuesKey: content}}})
		assert.Error(t, err)
	}
}

func TestExplicitKeycloakFlagsUpdateComponentValues(t *testing.T) {
	values := operatorValues{ComponentValues: map[string]map[string]any{
		"pm-keycloak-operator": {"idp": map[string]any{"allowUnverifiedEmails": true, "setDefaultPassword": true}, "replicaCount": 2},
	}}
	o := &Options{IDP: IDPKeycloak, keycloakFlags: []string{"allow-unverified-emails"}}
	updated, err := o.withKeycloakComponentValues(values)
	require.NoError(t, err)
	idp := updated.ComponentValues["pm-keycloak-operator"]["idp"].(map[string]any)
	assert.Equal(t, false, idp["allowUnverifiedEmails"])
	assert.Equal(t, true, idp["setDefaultPassword"])
	assert.Equal(t, 2, updated.ComponentValues["pm-keycloak-operator"]["replicaCount"])
}
