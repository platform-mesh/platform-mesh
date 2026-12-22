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
	"fmt"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/apis/authorization/migration"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type namedServiceConfiguration struct {
	name          pmcorev1alpha1.ServiceName
	configuration *pmcorev1alpha1.ServiceConfiguration
}

// applyServiceEnablement applies the instance's service enablement configuration.
// An absent or empty configuration disables all component services.
func applyServiceEnablement(services map[string]any, servicesConfig *pmcorev1alpha1.ServicesConfiguration) (map[string]any, error) {
	if servicesConfig == nil {
		servicesConfig = &pmcorev1alpha1.ServicesConfiguration{}
	}

	configurations := [...]namedServiceConfiguration{
		{name: pmcorev1alpha1.AccountOperator, configuration: servicesConfig.AccountOperator},
		{name: pmcorev1alpha1.AuthorizationController, configuration: servicesConfig.AuthorizationController},
		{name: pmcorev1alpha1.ExtensionManagerOperator, configuration: servicesConfig.ExtensionManagerOperator},
		{name: pmcorev1alpha1.PMKeycloakOperator, configuration: servicesConfig.PMKeycloakOperator},
		{name: pmcorev1alpha1.PMOpenFGAOperator, configuration: servicesConfig.PMOpenFGAOperator},
		{name: pmcorev1alpha1.ProviderOperator, configuration: servicesConfig.ProviderOperator},
		{name: pmcorev1alpha1.Infra, configuration: servicesConfig.Infra},
		{name: pmcorev1alpha1.KubernetesGraphQLGateway, configuration: servicesConfig.KubernetesGraphQLGateway},
		{name: pmcorev1alpha1.IAMService, configuration: servicesConfig.IAMService},
		{name: pmcorev1alpha1.PMOpenFGAAuthzWebhook, configuration: servicesConfig.PMOpenFGAAuthzWebhook},
		{name: pmcorev1alpha1.ExtensionManagerVirtualWorkspace, configuration: servicesConfig.ExtensionManagerVirtualWorkspace},
		{name: pmcorev1alpha1.Marketplace, configuration: servicesConfig.Marketplace},
		{name: pmcorev1alpha1.Portal, configuration: servicesConfig.Portal},
		{name: pmcorev1alpha1.MarketplaceUI, configuration: servicesConfig.MarketplaceUI},
		{name: pmcorev1alpha1.IAMUI, configuration: servicesConfig.IAMUI},
		{name: pmcorev1alpha1.OpenFGA, configuration: servicesConfig.OpenFGA},
		{name: pmcorev1alpha1.KCPOperator, configuration: servicesConfig.KCPOperator},
		{name: pmcorev1alpha1.KeycloakOperator, configuration: servicesConfig.KeycloakOperator},
		{name: pmcorev1alpha1.CNPGOperator, configuration: servicesConfig.CNPGOperator},
		{name: pmcorev1alpha1.TerminalControllerManager, configuration: servicesConfig.TerminalControllerManager},
		{name: pmcorev1alpha1.Observability, configuration: servicesConfig.Observability},
	}

	// Validate the entire configuration before changing any service settings.
	enabledByName := make(map[string]bool, len(configurations))
	for _, setting := range configurations {
		if setting.configuration == nil {
			continue
		}
		name := string(setting.name)
		if setting.configuration.Enabled {
			service, ok := services[name].(map[string]any)
			if !ok || service == nil {
				return nil, errors.New("service %q is enabled in spec.services but has no entry in the merged deployment configuration", setting.name)
			}
		}
		enabledByName[name] = setting.configuration.Enabled
	}

	// Apply CR flags while retaining deployment settings. Missing names are disabled.
	for name, raw := range services {
		if service, ok := raw.(map[string]any); ok && service != nil {
			service["enabled"] = enabledByName[name]
		}
	}
	return services, nil
}

func configureAuthorization(instance *pmcorev1alpha1.PlatformMesh, services map[string]any) error {
	if controller, ok := services[string(pmcorev1alpha1.AuthorizationController)].(map[string]any); ok && controller != nil {
		if err := unstructured.SetNestedField(controller, string(instance.AuthorizationBackend()), "values", "authorization", "backend"); err != nil {
			return err
		}
	}

	// Keep the v26.11 pause across the switch from profiles to service Secrets.
	if instance.Annotations[pmauthorization.MigratedBackendAnnotation] != "" {
		for _, name := range []string{"account-operator", "iam-service", "pm-openfga-operator"} {
			service, ok := services[name].(map[string]any)
			if !ok || service == nil {
				continue
			}
			existing, _, err := unstructured.NestedSlice(service, "postRenderers")
			if err != nil {
				return err
			}
			service["postRenderers"] = migration.Pause(existing)
		}
	}
	if openFGADisabled(instance) {
		for _, name := range []pmcorev1alpha1.ServiceName{pmcorev1alpha1.OpenFGA, pmcorev1alpha1.PMOpenFGAOperator, pmcorev1alpha1.PMOpenFGAAuthzWebhook} {
			if service, ok := services[string(name)].(map[string]any); ok && service != nil {
				service["enabled"] = false
			}
		}
	}
	return nil
}

// openFGADisabled reflects the active backend during and after the migration.
func openFGADisabled(instance *pmcorev1alpha1.PlatformMesh) bool {
	if status := instance.Status.Authorization; status != nil {
		return status.Backend == pmauthorization.BackendKube
	}
	return instance.AuthorizationBackend() == pmauthorization.BackendKube
}

// validateAuthorizationBackend rejects contradictory settings before their
// derived services and manifests can change the active authorizer.
func validateAuthorizationBackend(instance *pmcorev1alpha1.PlatformMesh) error {
	if HasFeatureToggle(instance, "feature-disable-openfga") {
		return fmt.Errorf("feature-disable-openfga was replaced by spec.authorization.backend: kube")
	}
	if status := instance.Status.Authorization; status != nil {
		if instance.AuthorizationBackend() != status.Backend {
			return fmt.Errorf("authorization backend is fixed at %s for this installation, requested %s", status.Backend, instance.AuthorizationBackend())
		}
		if !authorizationControllerEnabled(instance) {
			return fmt.Errorf("spec.services.authorization-controller must stay enabled once authorization is configured")
		}
	}
	if _, err := pmauthorization.ParseBackend(string(instance.AuthorizationBackend())); err != nil {
		return err
	}
	if authorizationControllerEnabled(instance) && instance.Status.Authorization == nil && len(instance.Status.KcpWorkspaces) > 0 {
		if instance.Annotations[pmauthorization.MigratedBackendAnnotation] != string(instance.AuthorizationBackend()) {
			return fmt.Errorf("run pmctl migrate --phase=before for the installed authorization backend before upgrading")
		}
	}
	if services := instance.Spec.Services; services != nil && !authorizationControllerEnabled(instance) {
		enabled := func(service *pmcorev1alpha1.ServiceConfiguration) bool {
			return service != nil && service.Enabled
		}
		if enabled(services.AccountOperator) || enabled(services.IAMService) ||
			(!openFGADisabled(instance) && enabled(services.PMOpenFGAOperator)) {
			return fmt.Errorf("spec.services.authorization-controller must be enabled when authorization writers are enabled")
		}
	}
	return nil
}

func authorizationControllerEnabled(instance *pmcorev1alpha1.PlatformMesh) bool {
	services := instance.Spec.Services
	return services != nil && services.AuthorizationController != nil && services.AuthorizationController.Enabled
}
