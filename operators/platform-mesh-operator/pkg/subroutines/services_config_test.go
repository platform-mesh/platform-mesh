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
				instance.Status.Conditions = []metav1.Condition{{Type: authorizationBindingsMigrated, Status: tc.condition}}
			}
			service := map[string]any{"values": map[string]any{"authorization": map[string]any{"backend": "overridden"}, "openfga": map[string]any{"endpoint": "an-openfga-instance"}}}
			accountOperator := map[string]any{}
			iam := map[string]any{}
			services, err := applyServiceEnablement(map[string]any{
				string(pmcorev1alpha1.AuthorizationController): service,
				string(pmcorev1alpha1.AccountOperator):         accountOperator,
				string(pmcorev1alpha1.IAMService):              iam,
			}, instance.Spec.Services)
			require.NoError(t, err)
			require.NoError(t, configureAuthorizationRollout(instance, services))
			require.Equal(t, tc.condition == metav1.ConditionTrue, accountOperator["values"].(map[string]any)["subroutines"].(map[string]any)["creatorBinding"].(map[string]any)["enabled"])
			require.Equal(t, tc.condition == metav1.ConditionTrue, iam["values"].(map[string]any)["roleBindings"].(map[string]any)["enabled"])
			require.Equal(t, tc.want, service["enabled"])
			require.Equal(t, map[string]any{
				"authorization": map[string]any{"backend": string(tc.backend)},
				"openfga":       map[string]any{"endpoint": "an-openfga-instance"},
			}, service["values"])
		})
	}
}
