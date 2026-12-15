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

func helmRelease(name string, observedGeneration int64, reconciling string) *unstructured.Unstructured {
	status := map[string]any{"observedGeneration": observedGeneration}
	if reconciling != "" {
		status["conditions"] = []any{map[string]any{
			"type": "Reconciling", "status": reconciling, "reason": "Progressing", "message": "Fulfilling prerequisites",
		}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2",
		"kind":       "HelmRelease",
		"metadata":   map[string]any{"name": name},
		"status":     status,
	}}
}

func TestHelmReleaseBusy(t *testing.T) {
	suspended := map[string]int64{"pm-keycloak-operator": 3}

	tests := []struct {
		name    string
		release *unstructured.Unstructured
		busy    bool
	}{
		{
			// The CI failure: the release was waiting for its chart when it was suspended.
			// helm-controller skipped it after that and never cleared Reconciling.
			name:    "suspended release with a stale Reconciling condition",
			release: helmRelease("pm-keycloak-operator", 3, "True"),
			busy:    false,
		},
		{
			name:    "suspended release not yet seen by helm-controller",
			release: helmRelease("pm-keycloak-operator", 2, ""),
			busy:    true,
		},
		{
			name:    "suspended release with an in-flight reconcile",
			release: helmRelease("pm-keycloak-operator", 2, "True"),
			busy:    true,
		},
		{
			name:    "release that was not suspended and reconciles",
			release: helmRelease("gateway", 1, "True"),
			busy:    true,
		},
		{
			name:    "release that was not suspended and is idle",
			release: helmRelease("gateway", 1, "False"),
			busy:    false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.busy, helmReleaseBusy(test.release, suspended))
		})
	}
}

func helmReleaseSpec(generation int64, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "release", "generation": generation},
		"spec":     spec,
	}}
}

func TestSuspendGeneration(t *testing.T) {
	chartRef := map[string]any{"chartRef": map[string]any{"kind": "OCIRepository", "name": "release"}}
	chart := map[string]any{"chart": map[string]any{"spec": map[string]any{"chart": "release"}}}
	both := map[string]any{"chartRef": chartRef["chartRef"], "chart": chart["chart"]}

	tests := []struct {
		name            string
		before, patched *unstructured.Unstructured
		want            int64
	}{
		{"new suspension with chartRef", helmReleaseSpec(2, chartRef), helmReleaseSpec(3, chartRef), 3},
		{"new suspension with chart template", helmReleaseSpec(2, chart), helmReleaseSpec(3, chart), 3},
		{"suspended before, generation unchanged", helmReleaseSpec(3, chartRef), helmReleaseSpec(3, chartRef), 0},
		{"chart reference helm-controller rejects", helmReleaseSpec(2, both), helmReleaseSpec(3, both), 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, suspendGeneration(test.before, test.patched))
		})
	}

	// A release with nothing to wait for is not busy, also with a stale Reconciling condition.
	assert.False(t, helmReleaseBusy(helmRelease("pm-keycloak-operator", 2, "True"), map[string]int64{"pm-keycloak-operator": 0}))
}

func managedHelmRelease(suspend any, owners ...string) *unstructured.Unstructured {
	spec := map[string]any{}
	if suspend != nil {
		spec["suspend"] = suspend
	}
	managedFields := make([]any, 0, 1+len(owners))
	managedFields = append(managedFields, map[string]any{
		"manager":    "helm-controller",
		"operation":  "Update",
		"fieldsType": "FieldsV1",
		"fieldsV1":   map[string]any{"f:status": map[string]any{"f:observedGeneration": map[string]any{}}},
	})
	for _, owner := range owners {
		managedFields = append(managedFields, map[string]any{
			"manager":    owner,
			"operation":  "Update",
			"fieldsType": "FieldsV1",
			"fieldsV1":   map[string]any{"f:spec": map[string]any{"f:suspend": map[string]any{}}},
		})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "release", "managedFields": managedFields},
		"spec":     spec,
	}}
}

func TestSuspendedOnlyBy(t *testing.T) {
	tests := []struct {
		name      string
		release   *unstructured.Unstructured
		suspended bool
	}{
		{
			// The upgrade failure: the operator renders no suspension for infra and
			// kcp-operator, so the one pauseHelmUpgrades set stayed on them.
			name:      "suspension only pmctl owns",
			release:   managedHelmRelease(true, "pmctl"),
			suspended: true,
		},
		{
			name:      "suspension the operator applies too",
			release:   managedHelmRelease(true, "pmctl", "platform-mesh-deployment"),
			suspended: false,
		},
		{
			name:      "suspension someone else set",
			release:   managedHelmRelease(true, "kubectl-patch"),
			suspended: false,
		},
		{
			name:      "release the operator resumed",
			release:   managedHelmRelease(false, "platform-mesh-operator"),
			suspended: false,
		},
		{
			name:      "release without a suspension",
			release:   managedHelmRelease(nil),
			suspended: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			suspended, err := suspendedOnlyBy(test.release, "pmctl")
			assert.NoError(t, err)
			assert.Equal(t, test.suspended, suspended)
		})
	}
}
