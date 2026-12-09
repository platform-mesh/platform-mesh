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
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"

	"k8s.io/apimachinery/pkg/api/meta"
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

const authorizationBindingsMigrated = "AuthorizationBindingsMigrated"

// configureAuthorizationRollout keeps reconcilers and writers on the same side
// of the installation's migration condition.
func configureAuthorizationRollout(instance *pmcorev1alpha1.PlatformMesh, services map[string]any) error {
	enabled := meta.IsStatusConditionTrue(instance.Status.Conditions, authorizationBindingsMigrated)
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
	return nil
}
