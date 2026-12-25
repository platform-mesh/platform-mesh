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
	"testing"

	"github.com/stretchr/testify/assert"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func deployedRelease(chartVersion, ready string, generation, observedGeneration int64, suspend bool) *unstructured.Unstructured {
	spec := map[string]any{}
	if suspend {
		spec["suspend"] = true
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "infra", "generation": generation},
		"spec":     spec,
		"status": map[string]any{
			"observedGeneration": observedGeneration,
			"history":            []any{map[string]any{"chartVersion": chartVersion}},
			"conditions": []any{map[string]any{
				"type": "Ready", "status": ready, "reason": "UpgradeSucceeded", "message": "Helm upgrade succeeded",
			}},
		},
	}}
}

func TestReleasePending(t *testing.T) {
	tests := []struct {
		name    string
		release *unstructured.Unstructured
		pending string
	}{
		{
			name:    "deployed the chart of the release",
			release: deployedRelease("26.12.0+ec8a401747e8", "True", 3, 3, false),
		},
		{
			// An upgrade left infra like this: ready, and still on the previous chart.
			name:    "suspended on the previous chart",
			release: deployedRelease("26.11.2+8b2b12992c3d", "True", 3, 3, true),
			pending: "suspended",
		},
		{
			name:    "ready on the previous chart",
			release: deployedRelease("26.11.2+8b2b12992c3d", "True", 3, 3, false),
			pending: `chart at "26.11.2": UpgradeSucceeded: Helm upgrade succeeded`,
		},
		{
			name:    "upgrading to the chart of the release",
			release: deployedRelease("26.12.0+ec8a401747e8", "Unknown", 3, 3, false),
			pending: "UpgradeSucceeded: Helm upgrade succeeded",
		},
		{
			name:    "values changed after the last upgrade",
			release: deployedRelease("26.12.0+ec8a401747e8", "True", 4, 3, false),
			pending: "UpgradeSucceeded: Helm upgrade succeeded",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.pending, releasePending(test.release, "26.12.0"))
		})
	}
}

func TestChartInstallsGatewayAPI(t *testing.T) {
	for name, tc := range map[string]struct {
		defaults map[string]any
		want     bool
	}{
		"26.10 brings its own CRD chart":      {map[string]any{"gateway-api-crds": map[string]any{"enabled": true}}, true},
		"26.11 brings the CRDs with Traefik":  {map[string]any{"traefik-crds": map[string]any{"gatewayAPIExperimental": true}}, true},
		"later charts leave them to upstream": {map[string]any{"traefik-crds": map[string]any{"gatewayAPI": false, "gatewayAPIExperimental": false}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := chartInstallsGatewayAPI(tc.defaults); got != tc.want {
				t.Errorf("chartInstallsGatewayAPI() = %v, want %v", got, tc.want)
			}
		})
	}
}
