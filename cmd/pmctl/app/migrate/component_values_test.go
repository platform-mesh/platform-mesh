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

package migrate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"
)

func TestMigrationUpdatesComponentMap(t *testing.T) {
	profile := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: profileConfigMap, Namespace: "test"}, Data: map[string]string{profileKey: "components: {services: {openfga: {}}}"}}
	values := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "openfga-values-override", Namespace: "test"}, Data: map[string]string{"values.yaml": "replicaCount: 2\ndatastore:\n  engine: postgres\n"}}
	hr := migrationHelmRelease(map[string]any{"image": map[string]any{"tag": "ocm-pin"}})
	kube := fake.NewClientset(profile, values)
	e := &Env{Namespace: "test", kube: kube, dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), hr)}
	replicaCount, found, err := e.helmValue(context.Background(), "openfga", "replicaCount")
	require.NoError(t, err)
	assert.True(t, found)
	assert.EqualValues(t, 2, replicaCount)
	tag, found, err := e.helmValue(context.Background(), "openfga", "image", "tag")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "ocm-pin", tag)
	require.NoError(t, e.setProfile(context.Background(), map[string]any{openfgaPath + ".replicaCount": 0}))
	current, err := kube.CoreV1().ConfigMaps("test").Get(context.Background(), values.Name, metav1.GetOptions{})
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(current.Data["values.yaml"]), &payload))
	assert.EqualValues(t, 0, payload["replicaCount"])
	assert.Equal(t, map[string]any{"engine": "postgres"}, payload["datastore"])
	currentProfile, err := kube.CoreV1().ConfigMaps("test").Get(context.Background(), profile.Name, metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, profile.Data, currentProfile.Data, "no ordinary values should be inserted into the migrated profile")
}

func TestMigrationRetainsInlineEdits(t *testing.T) {
	for _, referenced := range []bool{false, true} {
		hr := migrationHelmRelease(map[string]any{"replicaCount": int64(1)})
		if !referenced {
			delete(hr.Object["spec"].(map[string]any), "valuesFrom")
		}
		e := &Env{Namespace: "test", dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), hr)}
		updates := map[string]any{openfgaPath + ".replicaCount": 0}
		inline, components, err := e.partitionComponentValues(context.Background(), updates)
		require.NoError(t, err)
		assert.Equal(t, updates, inline)
		assert.Empty(t, components)
	}
}

func TestMigrationRetainsProfileEditsWithoutRelease(t *testing.T) {
	e := &Env{Namespace: "test", dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())}
	updates := map[string]any{openfgaPath + ".replicaCount": 0}
	inline, components, err := e.partitionComponentValues(context.Background(), updates)
	require.NoError(t, err)
	assert.Equal(t, updates, inline)
	assert.Empty(t, components)
}

func migrationHelmRelease(values map[string]any) *unstructured.Unstructured {
	hr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"name": "openfga", "namespace": "test"},
		"spec": map[string]any{
			"valuesFrom": []any{map[string]any{"kind": "ConfigMap", "name": "openfga-values-override", "optional": true}},
		},
	}}
	if values != nil {
		hr.Object["spec"].(map[string]any)["values"] = values
	}
	return hr
}

func TestMigrationCreatesMissingComponentMap(t *testing.T) {
	profile := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: profileConfigMap, Namespace: "test"}, Data: map[string]string{profileKey: "components: {services: {openfga: {}}}"}}
	kube := fake.NewClientset(profile)
	e := &Env{Namespace: "test", kube: kube, dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), migrationHelmRelease(nil))}
	require.NoError(t, e.setProfile(context.Background(), map[string]any{openfgaPath + ".replicaCount": 2}))
	cm, err := kube.CoreV1().ConfigMaps("test").Get(context.Background(), "openfga-values-override", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "Enabled", cm.Labels["reconcile.fluxcd.io/watch"])
	var values map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data["values.yaml"]), &values))
	assert.EqualValues(t, 2, values["replicaCount"])
}

func TestMigrationOptionalComponentReference(t *testing.T) {
	for _, tc := range []struct {
		name     string
		optional bool
		data     map[string]string
		wantErr  bool
	}{
		{name: "missing optional map", optional: true},
		{name: "missing required map", wantErr: true},
		{name: "missing values key", optional: true, data: map[string]string{}, wantErr: true},
		{name: "invalid YAML", optional: true, data: map[string]string{"values.yaml": "replicaCount: ["}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kube := fake.NewClientset()
			if tc.data != nil {
				_, err := kube.CoreV1().ConfigMaps("test").Create(context.Background(), &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: "openfga-values-override", Namespace: "test"}, Data: tc.data,
				}, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			hr := &unstructured.Unstructured{Object: map[string]any{
				"metadata": map[string]any{"namespace": "test"},
				"spec": map[string]any{"valuesFrom": []any{map[string]any{
					"kind": "ConfigMap", "name": "openfga-values-override", "optional": tc.optional,
				}}},
			}}
			e := &Env{kube: kube}
			_, found, err := e.componentMapValue(context.Background(), hr, "replicaCount")
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.False(t, found)
		})
	}
}
