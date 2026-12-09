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

// configureAuthorizationRollout keeps reconcilers and writers on the same side
// of the installation's migration condition.
func configureAuthorizationRollout(instance *pmcorev1alpha1.PlatformMesh, services map[string]any) error {
	enabled := instance.AuthorizationBindingsReady()
	if controller, ok := services[string(pmcorev1alpha1.AuthorizationController)].(map[string]any); ok && controller != nil {
		if !enabled {
			controller["enabled"] = false
		}
		if err := unstructured.SetNestedField(controller, string(instance.AuthorizationBackend()), "values", "authorization", "backend"); err != nil {
			return err
		}
	}

	for _, service := range []struct {
		name pmcorev1alpha1.ServiceName
		path []string
	}{
		{name: pmcorev1alpha1.AccountOperator, path: []string{"values", "subroutines", "creatorBinding", "enabled"}},
		{name: pmcorev1alpha1.IAMService, path: []string{"values", "roleBindings", "enabled"}},
	} {
		config, ok := services[string(service.name)].(map[string]any)
		if ok && config != nil {
			if err := unstructured.SetNestedField(config, enabled, service.path...); err != nil {
				return err
			}
		}
	}
	if service, ok := services[string(pmcorev1alpha1.PMOpenFGAOperator)].(map[string]any); ok && service != nil {
		if err := unstructured.SetNestedField(service, enabled, "values", "authorizationMigration", "creatorBindings"); err != nil {
			return err
		}
	}

	if status := instance.Status.Authorization; status != nil {
		paused := status.Phase == pmcorev1alpha1.AuthorizationQuiescing ||
			status.Phase == pmcorev1alpha1.AuthorizationImporting ||
			status.Phase == pmcorev1alpha1.AuthorizationActivating
		for _, name := range []pmcorev1alpha1.ServiceName{pmcorev1alpha1.IAMService, pmcorev1alpha1.AccountOperator, pmcorev1alpha1.PMOpenFGAOperator} {
			config, ok := services[string(name)].(map[string]any)
			if ok && config != nil {
				if err := unstructured.SetNestedField(config, paused, "values", "authorizationMigration", "pauseWriters"); err != nil {
					return err
				}
			}
		}
		if controller, ok := services[string(pmcorev1alpha1.AuthorizationController)].(map[string]any); ok && controller != nil {
			if err := unstructured.SetNestedField(controller, "", "values", "migration", "inventory"); err != nil {
				return err
			}
			if status.Phase == pmcorev1alpha1.AuthorizationImporting {
				controller["enabled"] = true
				if err := unstructured.SetNestedField(controller, authorizationInventoryName(instance), "values", "migration", "inventory"); err != nil {
					return err
				}
				if err := unstructured.SetNestedField(controller, string(instance.UID), "values", "migration", "owner"); err != nil {
					return err
				}
			}
		}
	}
	if openFGADisabled(instance) {
		for _, name := range []pmcorev1alpha1.ServiceName{pmcorev1alpha1.OpenFGA, pmcorev1alpha1.PMOpenFGAOperator, pmcorev1alpha1.PMOpenFGAAuthzWebhook} {
			if service, ok := services[string(name)].(map[string]any); ok && service != nil {
				service["enabled"] = false
			}
		}
		if service, ok := services["access-virtual-workspace"].(map[string]any); ok && service != nil {
			if err := unstructured.SetNestedField(service, "rbac", "values", "provider"); err != nil {
				return err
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
		if !authorizationRolloutRequested(instance) {
			return fmt.Errorf("spec.services.authorization-controller must stay enabled after authorization rollout starts")
		}
	}
	_, err := pmauthorization.ParseBackend(string(instance.AuthorizationBackend()))
	return err
}

func authorizationRolloutRequested(instance *pmcorev1alpha1.PlatformMesh) bool {
	services := instance.Spec.Services
	return services != nil && services.AuthorizationController != nil && services.AuthorizationController.Enabled
}
