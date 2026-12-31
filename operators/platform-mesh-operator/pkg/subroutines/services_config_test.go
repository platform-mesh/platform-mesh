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
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestConfigureAuthorization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		enabled bool
		backend pmauthorization.Backend
		want    bool
	}{
		{name: "ready for OpenFGA", enabled: true, backend: pmauthorization.BackendOpenFGA, want: true},
		{name: "ready for kube", enabled: true, backend: pmauthorization.BackendKube, want: true},
		{name: "explicitly disabled", backend: pmauthorization.BackendKube},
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
			require.NoError(t, configureAuthorization(instance, services))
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

func TestAuthorizationWriterDependencies(t *testing.T) {
	enabled := &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
	for _, tc := range []struct {
		name      string
		services  pmcorev1alpha1.ServicesConfiguration
		backend   pmauthorization.Backend
		wantError bool
	}{
		{name: "IAM needs the controller", services: pmcorev1alpha1.ServicesConfiguration{IAMService: enabled}, wantError: true},
		{name: "account operator needs the controller", services: pmcorev1alpha1.ServicesConfiguration{AccountOperator: enabled}, wantError: true},
		{name: "OpenFGA writers need the controller", services: pmcorev1alpha1.ServicesConfiguration{PMOpenFGAOperator: enabled}, wantError: true},
		{name: "kube forces OpenFGA off", services: pmcorev1alpha1.ServicesConfiguration{PMOpenFGAOperator: enabled}, backend: pmauthorization.BackendKube},
		{name: "writers with controller", services: pmcorev1alpha1.ServicesConfiguration{IAMService: enabled, AuthorizationController: enabled}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{Services: &tc.services}}
			if tc.backend != "" {
				instance.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: tc.backend}
			}
			err := validateAuthorizationBackend(instance)
			if tc.wantError {
				require.ErrorContains(t, err, "spec.services.authorization-controller")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestAuthorizationBackendIsFixed(t *testing.T) {
	instance := &pmcorev1alpha1.PlatformMesh{
		Spec: pmcorev1alpha1.PlatformMeshSpec{Services: &pmcorev1alpha1.ServicesConfiguration{
			AuthorizationController: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		}},
		Status: pmcorev1alpha1.PlatformMeshStatus{KcpWorkspaces: []pmcorev1alpha1.KcpWorkspace{{Name: "root:orgs"}}},
	}
	require.NoError(t, validateAuthorizationBackend(instance), "an installation of an earlier release upgrades without preparation")
	instance.Status.Authorization = &pmcorev1alpha1.AuthorizationStatus{Backend: pmauthorization.BackendKube}
	require.ErrorContains(t, validateAuthorizationBackend(instance), "fixed at kube")
}

// An installation of an earlier release has no backend in its status, so a
// running OpenFGA tells which one it has.
func TestUpgradeKeepsAuthorizationBackend(t *testing.T) {
	t.Parallel()
	openfga := newDeploymentResource(deploymentTechFluxCD)
	openfga.SetName("openfga")
	openfga.SetNamespace("platform-mesh-system")
	workspaces := []pmcorev1alpha1.KcpWorkspace{{Name: "root:orgs"}}
	for _, tc := range []struct {
		name       string
		backend    pmauthorization.Backend
		workspaces []pmcorev1alpha1.KcpWorkspace
		releases   []ctrlruntimeclient.Object
		wantError  bool
	}{
		{name: "OpenFGA stays OpenFGA", backend: pmauthorization.BackendOpenFGA, workspaces: workspaces, releases: []ctrlruntimeclient.Object{openfga}},
		{name: "kube stays kube", backend: pmauthorization.BackendKube, workspaces: workspaces},
		{name: "OpenFGA to kube", backend: pmauthorization.BackendKube, workspaces: workspaces, releases: []ctrlruntimeclient.Object{openfga}, wantError: true},
		{name: "fresh kube", backend: pmauthorization.BackendKube},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &pmcorev1alpha1.PlatformMesh{
				ObjectMeta: metav1.ObjectMeta{Name: "platform-mesh", Namespace: "platform-mesh-system"},
				Spec: pmcorev1alpha1.PlatformMeshSpec{
					Authorization: &pmcorev1alpha1.Authorization{Backend: tc.backend},
					Services:      &pmcorev1alpha1.ServicesConfiguration{AuthorizationController: &pmcorev1alpha1.ServiceConfiguration{Enabled: true}},
				},
				Status: pmcorev1alpha1.PlatformMeshStatus{KcpWorkspaces: tc.workspaces},
			}
			sub := &DeploymentSubroutine{
				clientInfra: fake.NewClientBuilder().WithScheme(runtime.NewScheme()).WithObjects(tc.releases...).Build(),
				cfgOperator: &config.OperatorConfig{},
			}
			_, err := sub.Process(t.Context(), instance)
			if tc.wantError {
				require.ErrorContains(t, err, "cannot switch")
				require.Nil(t, instance.Status.Authorization)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.backend, instance.Status.Authorization.Backend)
		})
	}
}
