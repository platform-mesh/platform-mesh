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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/platform-mesh-operator/gotemplates"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/apimachinery/pkg/util/managedfields/managedfieldstest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"
)

func componentTemplateVars(config map[string]any) map[string]any {
	return map[string]any{
		"values":              map[string]any{"services": map[string]any{"openfga": config}},
		"deploymentNamespace": "controllers", "releaseNamespace": "workloads",
	}
}

func TestComponentFluxValuesReference(t *testing.T) {
	sub := &DeploymentSubroutine{gotemplates: gotemplates.Resources}
	for _, values := range []map[string]any{nil, {"image": map[string]any{"tag": "ocm-pin"}}} {
		config := map[string]any{"enabled": true, "external": true, "values": values}
		rendered, err := sub.renderTemplateFile("components/infra/helmreleases.yaml", componentTemplateVars(config), testLogger(t))
		require.NoError(t, err)
		require.Len(t, rendered, 1)
		assert.Equal(t, "controllers", rendered[0].GetNamespace())
		spec := rendered[0].Object["spec"].(map[string]any)
		assert.Equal(t, []any{map[string]any{"kind": "ConfigMap", "name": "openfga-values-override", "valuesKey": "values.yaml", "optional": true}}, spec["valuesFrom"])
		if values == nil {
			assert.NotContains(t, spec, "values", "no empty inline payload should hide chart defaults")
		} else {
			assert.Equal(t, values, spec["values"])
		}
	}
}

func TestComponentArgoSingleChartUsesSources(t *testing.T) {
	for _, chartType := range []string{"helmRepo", "gitRepo", "oci"} {
		t.Run(chartType, func(t *testing.T) {
			sub := &DeploymentSubroutine{gotemplates: gotemplates.Resources}
			config := map[string]any{
				"enabled": true, chartType: true,
				"values": map[string]any{"replicaCount": 3},
			}
			rendered, err := sub.renderTemplateFile("components/infra/applications.yaml", componentTemplateVars(config), testLogger(t))
			require.NoError(t, err)
			require.Len(t, rendered, 1)
			spec := rendered[0].Object["spec"].(map[string]any)
			require.NotContains(t, spec, "source")
			require.Len(t, spec["sources"], 1)
			source, err := ArgoChartSource(rendered[0].Object)
			require.NoError(t, err)
			if chartType == "gitRepo" {
				assert.Equal(t, "openfga", source["path"])
			} else {
				assert.Equal(t, "openfga", source["chart"])
				helm := source["helm"].(map[string]any)
				assert.NotContains(t, helm, "valuesObject")
				assert.YAMLEq(t, "replicaCount: 3", helm["values"].(string))
			}
		})
	}
}

func TestArgoReconciliationKeepsChartWhenRemovingValuesSources(t *testing.T) {
	sub := &DeploymentSubroutine{gotemplates: gotemplates.Resources}
	config := map[string]any{
		"enabled":       true,
		"valueFiles":    []any{"$overrides/openfga.yaml"},
		"valuesSources": []any{map[string]any{"repoURL": "https://example.com/ops.git", "targetRevision": "main", "ref": "overrides"}},
	}
	rendered, err := sub.renderTemplateFile("components/infra/applications.yaml", componentTemplateVars(config), testLogger(t))
	require.NoError(t, err)
	require.Len(t, rendered, 1)
	manager := managedfieldstest.NewTestFieldManager(managedfields.NewDeducedTypeConverter(), argoApplicationGVK)
	require.NoError(t, manager.Apply(rendered[0], fieldManagerDeployment, true))
	existing := manager.Live().(*unstructured.Unstructured).DeepCopy()
	source, err := ArgoChartSource(existing.Object)
	require.NoError(t, err)
	source["repoURL"] = "charts.example.com"
	source["targetRevision"] = "1.2.3"
	source["helm"].(map[string]any)["values"] = "replicaCount: 3\n"
	// A Resource update takes ownership of the atomic sources list.
	require.NoError(t, manager.Update(existing, "platform-mesh-resource"))
	sub.clientInfra = fake.NewClientBuilder().WithObjects(existing).Build()
	sub.imageVersionStore = NewImageVersionStore()
	sub.imageVersionStore.Set(existing.GetNamespace(), existing.GetName(), "image.tag", "ocm-pin")

	delete(config, "valuesSources")
	delete(config, "valueFiles")
	rendered, err = sub.renderTemplateFile("components/infra/applications.yaml", componentTemplateVars(config), testLogger(t))
	require.NoError(t, err)
	require.Len(t, rendered, 1)
	desired := rendered[0]
	require.NoError(t, sub.infraManifestPostProcess(context.Background(), testLogger(t), nil)(context.Background(), desired))
	require.NoError(t, manager.Apply(desired, fieldManagerDeployment, true))
	actual := manager.Live().(*unstructured.Unstructured)
	spec := actual.Object["spec"].(map[string]any)
	require.NotContains(t, spec, "source")
	require.Len(t, spec["sources"], 1, "the values repository must be removed after Resource reconciliation")
	source, err = ArgoChartSource(actual.Object)
	require.NoError(t, err)
	assert.Equal(t, "charts.example.com", source["repoURL"])
	assert.Equal(t, "1.2.3", source["targetRevision"])
	helm := source["helm"].(map[string]any)
	assert.NotContains(t, helm, "valueFiles")
	assert.YAMLEq(t, "replicaCount: 3\nimage:\n  tag: ocm-pin\n", helm["values"].(string))
}

func TestArgoReconciliationAdoptsLegacySource(t *testing.T) {
	existing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "openfga", "namespace": "controllers"},
		"spec": map[string]any{"source": map[string]any{
			"repoURL": "charts.example.com", "chart": "openfga", "targetRevision": "1.2.3",
		}},
	}}
	sub := &DeploymentSubroutine{
		gotemplates:       gotemplates.Resources,
		clientInfra:       fake.NewClientBuilder().WithObjects(existing).Build(),
		imageVersionStore: NewImageVersionStore(),
	}
	sub.imageVersionStore.Set(existing.GetNamespace(), existing.GetName(), "image.tag", "ocm-pin")
	rendered, err := sub.renderTemplateFile("components/infra/applications.yaml", componentTemplateVars(map[string]any{"enabled": true}), testLogger(t))
	require.NoError(t, err)
	require.Len(t, rendered, 1)
	desired := rendered[0]
	require.NoError(t, sub.infraManifestPostProcess(context.Background(), testLogger(t), nil)(context.Background(), desired))
	require.NotContains(t, desired.Object["spec"], "source")
	require.Len(t, desired.Object["spec"].(map[string]any)["sources"], 1)
	source, err := ArgoChartSource(desired.Object)
	require.NoError(t, err)
	assert.Equal(t, "charts.example.com", source["repoURL"])
	assert.Equal(t, "1.2.3", source["targetRevision"])
	assert.YAMLEq(t, "image:\n  tag: ocm-pin\n", source["helm"].(map[string]any)["values"].(string))
}

func TestComponentArgoGitValues(t *testing.T) {
	for _, chartType := range []string{"helmRepo", "gitRepo", "oci"} {
		t.Run(chartType, func(t *testing.T) {
			sub := &DeploymentSubroutine{gotemplates: gotemplates.Resources}
			gitSource := map[string]any{"repoURL": "https://example.com/ops.git", "targetRevision": "main", "ref": "overrides"}
			config := map[string]any{
				"enabled": true, chartType: true, "skipCrds": true,
				"valuesSources":           []any{gitSource},
				"valueFiles":              []any{"$overrides/clusters/dev/openfga.yaml"},
				"ignoreMissingValueFiles": true,
				"values":                  map[string]any{"image": map[string]any{"tag": "ocm-pin"}},
			}
			rendered, err := sub.renderTemplateFile("components/infra/applications.yaml", componentTemplateVars(config), testLogger(t))
			require.NoError(t, err)
			require.Len(t, rendered, 1)
			app := rendered[0]
			destination, _, err := unstructured.NestedString(app.Object, "spec", "destination", "namespace")
			require.NoError(t, err)
			assert.Equal(t, "workloads", destination)
			spec := app.Object["spec"].(map[string]any)
			assert.NotContains(t, spec, "source")
			sources := spec["sources"].([]any)
			require.Len(t, sources, 2)
			assert.Equal(t, gitSource, sources[1])
			source, err := ArgoChartSource(app.Object)
			require.NoError(t, err)
			helm := source["helm"].(map[string]any)
			assert.Equal(t, []any{"$overrides/clusters/dev/openfga.yaml"}, helm["valueFiles"])
			assert.Equal(t, true, helm["ignoreMissingValueFiles"])
			assert.Equal(t, true, helm["skipCrds"])
			assert.NotContains(t, helm, "values")
			assert.Equal(t, config["values"], helm["valuesObject"])
			if chartType == "gitRepo" {
				assert.Equal(t, "openfga", source["path"])
			}
		})
	}
}

func TestArgoReconciliationPreservesLocalValuesAndSources(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "openfga", "namespace": "controllers"},
		"spec": map[string]any{"sources": []any{
			map[string]any{"repoURL": "charts.example.com", "chart": "openfga", "targetRevision": "1.2.3", "helm": map[string]any{"values": "replicaCount: 2\nextraVolumes: []\n"}},
			map[string]any{"repoURL": "https://example.com/ops.git", "targetRevision": "main", "ref": "overrides"},
		}},
	}}
	client := fake.NewClientBuilder().WithObjects(app).Build()
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(argoApplicationGVK)
	require.NoError(t, client.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(app), existing))
	desired := app.DeepCopy()
	source, err := ArgoChartSource(desired.Object)
	require.NoError(t, err)
	source["repoURL"] = argoPlaceholderRepoURL
	source["targetRevision"] = argoPlaceholderRepoURL
	delete(source["helm"].(map[string]any), "values")
	desired.Object["spec"].(map[string]any)["sources"].([]any)[1].(map[string]any)["targetRevision"] = "release"
	store := NewImageVersionStore()
	store.Set(app.GetNamespace(), app.GetName(), "image.tag", "new-pin")
	sub := &DeploymentSubroutine{clientInfra: client, imageVersionStore: store}
	require.NoError(t, sub.infraManifestPostProcess(context.Background(), testLogger(t), nil)(context.Background(), desired))
	assert.Equal(t, "charts.example.com", source["repoURL"])
	assert.Equal(t, "1.2.3", source["targetRevision"])
	assert.Equal(t, existing.GetResourceVersion(), desired.GetResourceVersion())
	helm := source["helm"].(map[string]any)
	require.NotContains(t, helm, "valuesObject")
	assert.YAMLEq(t, "replicaCount: 2\nextraVolumes: []\nimage:\n  tag: new-pin\n", helm["values"].(string))
	assert.Equal(t, "release", desired.Object["spec"].(map[string]any)["sources"].([]any)[1].(map[string]any)["targetRevision"])
}

func TestKindProfileRendersReferencesAndProvisionsCredentials(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "charts", "platform-mesh-operator", "files", "kind-profile.yaml"))
	require.NoError(t, err)
	var profile corev1.ConfigMap
	require.NoError(t, yaml.Unmarshal(raw, &profile))
	sub, inst := newSubroutineWithProfile(t, profile.Data[profileConfigMapKey], "platform-mesh", "platform-mesh-system", config.RemoteClusterConfig{})
	inst.Spec.Services = shippedServices()
	vars, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
	require.NoError(t, err)
	releases, err := sub.renderTemplateFile("components/infra/helmreleases.yaml", vars, testLogger(t))
	require.NoError(t, err)
	require.NotEmpty(t, releases)
	for _, release := range releases {
		refs, found, err := unstructured.NestedSlice(release.Object, "spec", "valuesFrom")
		require.NoError(t, err)
		require.True(t, found, release.GetName())
		require.Len(t, refs, 1)
		assert.Equal(t, release.GetName()+"-values-override", refs[0].(map[string]any)["name"])
	}
	require.NoError(t, sub.ensureInfraCredentials(context.Background(), inst, vars))
	for _, name := range []string{"cnpg-keycloak-user", "cnpg-openfga-user", "keycloak-admin"} {
		var secret corev1.Secret
		require.NoError(t, sub.clientRuntime.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: name, Namespace: inst.Namespace}, &secret))
		assert.NotEmpty(t, secret.Data["password"])
	}
}
