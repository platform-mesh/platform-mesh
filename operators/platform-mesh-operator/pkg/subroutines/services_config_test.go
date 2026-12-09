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
	"testing"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestAuthorizationControllerWaitsForMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		enabled   bool
		condition metav1.ConditionStatus
		backend   pmauthorization.Backend
		want      bool
	}{
		{name: "before migration", enabled: true, backend: pmauthorization.BackendOpenFGA},
		{name: "failed migration", enabled: true, condition: metav1.ConditionFalse, backend: pmauthorization.BackendOpenFGA},
		{name: "ready for OpenFGA", enabled: true, condition: metav1.ConditionTrue, backend: pmauthorization.BackendOpenFGA, want: true},
		{name: "ready for kube", enabled: true, condition: metav1.ConditionTrue, backend: pmauthorization.BackendKube, want: true},
		{name: "explicitly disabled", condition: metav1.ConditionTrue, backend: pmauthorization.BackendKube},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &pmcorev1alpha1.PlatformMesh{
				Spec: pmcorev1alpha1.PlatformMeshSpec{
					Authorization: &pmcorev1alpha1.Authorization{Backend: tc.backend},
					Services: &pmcorev1alpha1.ServicesConfiguration{
						AuthorizationController: &pmcorev1alpha1.ServiceConfiguration{Enabled: tc.enabled},
					},
				},
			}
			if tc.condition != "" {
				instance.Status.Conditions = []metav1.Condition{{Type: pmcorev1alpha1.AuthorizationBindingsMigrated, Status: tc.condition}}
			}
			service := map[string]any{"values": map[string]any{"authorization": map[string]any{"backend": "overridden"}, "openfga": map[string]any{"endpoint": "an-openfga-instance"}}}
			accountOperator := map[string]any{}
			iam := map[string]any{}
			fgaServices := &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
			instance.Spec.Services.OpenFGA = fgaServices
			instance.Spec.Services.PMOpenFGAOperator = fgaServices
			instance.Spec.Services.PMOpenFGAAuthzWebhook = fgaServices
			services, err := applyServiceEnablement(map[string]any{
				string(pmcorev1alpha1.AuthorizationController): service,
				string(pmcorev1alpha1.AccountOperator):         accountOperator,
				string(pmcorev1alpha1.IAMService):              iam,
				string(pmcorev1alpha1.OpenFGA):                 map[string]any{},
				string(pmcorev1alpha1.PMOpenFGAOperator):       map[string]any{},
				string(pmcorev1alpha1.PMOpenFGAAuthzWebhook):   map[string]any{},
			}, instance.Spec.Services)
			require.NoError(t, err)
			require.NoError(t, configureAuthorizationRollout(instance, services))
			kubeActive := tc.backend == pmauthorization.BackendKube
			require.Equal(t, kubeActive, openFGADisabled(instance))
			for _, name := range []pmcorev1alpha1.ServiceName{pmcorev1alpha1.OpenFGA, pmcorev1alpha1.PMOpenFGAOperator, pmcorev1alpha1.PMOpenFGAAuthzWebhook} {
				require.Equal(t, !kubeActive, services[string(name)].(map[string]any)["enabled"])
			}
			require.Equal(t, tc.want, service["enabled"])
			require.Equal(t, map[string]any{
				"authorization": map[string]any{"backend": string(tc.backend)},
				"openfga":       map[string]any{"endpoint": "an-openfga-instance"},
			}, service["values"])
		})
	}
}

func TestAuthorizationBackendRejectsLegacyToggle(t *testing.T) {
	t.Parallel()
	instance := &pmcorev1alpha1.PlatformMesh{
		Spec: pmcorev1alpha1.PlatformMeshSpec{
			FeatureToggles: []pmcorev1alpha1.FeatureToggle{{Name: "feature-disable-openfga"}},
		},
	}
	require.ErrorContains(t, validateAuthorizationBackend(instance), "replaced by spec.authorization.backend: kube")
	instance.Spec.FeatureToggles = nil
	instance.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube}
	require.NoError(t, validateAuthorizationBackend(instance))
	require.True(t, openFGADisabled(instance))
}

func TestBindingOnlyWorkloadsFollowAuthorizationRollout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		phase         pmcorev1alpha1.AuthorizationMigrationPhase
		existing      bool
		wantIAM       bool
		wantLifecycle bool
		wantImport    bool
	}{
		{name: "fresh bootstraps account APIs", phase: pmcorev1alpha1.AuthorizationPreparing, wantLifecycle: true},
		{name: "upgrade drains writers", phase: pmcorev1alpha1.AuthorizationQuiescing, existing: true},
		{name: "upgrade runs the import", phase: pmcorev1alpha1.AuthorizationImporting, existing: true, wantImport: true},
		{name: "upgrade waits for controller", phase: pmcorev1alpha1.AuthorizationActivating, existing: true},
		{name: "active resumes all writers", phase: pmcorev1alpha1.AuthorizationActive, existing: true, wantIAM: true, wantLifecycle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &pmcorev1alpha1.PlatformMesh{
				ObjectMeta: metav1.ObjectMeta{Name: "mesh", UID: "mesh-uid"},
				Status: pmcorev1alpha1.PlatformMeshStatus{Authorization: &pmcorev1alpha1.AuthorizationStatus{
					Backend: pmauthorization.BackendOpenFGA, Phase: tc.phase, Existing: tc.existing,
				}},
			}
			controller := map[string]any{"enabled": true}
			services := map[string]any{string(pmcorev1alpha1.AuthorizationController): controller}
			for _, name := range []pmcorev1alpha1.ServiceName{pmcorev1alpha1.IAMService, pmcorev1alpha1.AccountOperator, pmcorev1alpha1.PMOpenFGAOperator} {
				services[string(name)] = map[string]any{"enabled": true}
			}
			require.NoError(t, configureAuthorizationRollout(instance, services))
			for _, writer := range []struct {
				name pmcorev1alpha1.ServiceName
				runs bool
			}{
				{pmcorev1alpha1.IAMService, tc.wantIAM},
				{pmcorev1alpha1.AccountOperator, tc.wantLifecycle},
				{pmcorev1alpha1.PMOpenFGAOperator, tc.wantLifecycle},
			} {
				paused, found, err := unstructured.NestedBool(services, string(writer.name), "values", "authorizationMigration", "pauseWriters")
				require.NoError(t, err)
				require.True(t, found)
				require.Equal(t, !writer.runs, paused)
			}
			inventory, _, err := unstructured.NestedString(controller, "values", "migration", "inventory")
			require.NoError(t, err)
			if tc.wantImport {
				require.Equal(t, authorizationInventoryName(instance), inventory)
				require.Equal(t, true, controller["enabled"])
			} else {
				require.Empty(t, inventory)
			}
		})
	}
}
