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

package resource

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestArgoSourcePatchPreservesValuesSources(t *testing.T) {
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
		"metadata": map[string]any{"name": "openfga", "namespace": "controllers"},
		"spec": map[string]any{"sources": []any{
			map[string]any{"repoURL": "charts.example.com", "chart": "openfga", "targetRevision": "1.0.0", "helm": map[string]any{"values": "replicaCount: 2"}},
			map[string]any{"repoURL": "https://example.com/values.git", "targetRevision": "main", "ref": "overrides"},
		}},
	}}
	client := fake.NewClientBuilder().WithObjects(app).Build()
	existing := app.DeepCopy()
	require.NoError(t, client.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(app), existing))
	updated := existing.DeepCopy()
	source, err := subroutines.ArgoChartSource(updated.Object)
	require.NoError(t, err)
	source["targetRevision"] = "2.0.0"
	require.NoError(t, subroutines.SetArgoImageValues(updated.Object, []subroutines.ImageVersion{{Path: "image.tag", Version: "new-pin"}}))
	r := &ResourceSubroutine{client: client}
	require.NoError(t, r.patchArgoSource(context.Background(), existing, updated, "ocm-resource", "repoURL", "targetRevision"))
	actual := app.DeepCopy()
	require.NoError(t, client.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(app), actual))
	sources := actual.Object["spec"].(map[string]any)["sources"].([]any)
	require.Len(t, sources, 2)
	assert.Equal(t, app.Object["spec"].(map[string]any)["sources"].([]any)[1], sources[1])
	helm := sources[0].(map[string]any)["helm"].(map[string]any)
	require.NotContains(t, helm, "valuesObject")
	assert.YAMLEq(t, "replicaCount: 2\nimage:\n  tag: new-pin\n", helm["values"].(string))
	assert.Equal(t, "2.0.0", sources[0].(map[string]any)["targetRevision"])
	// A stale list update must not overwrite a later developer edit.
	err = r.patchArgoSource(context.Background(), existing, updated, "ocm-resource", "repoURL", "targetRevision")
	assert.True(t, apierrors.IsConflict(err), "stale resourceVersion should fail: %v", err)
}
