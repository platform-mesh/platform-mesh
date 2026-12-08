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
	"context"
	"fmt"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

const (
	// ServiceValuesSecretLabel marks Secrets that supply service chart values.
	ServiceValuesSecretLabel = "platform-mesh.io/service-values"

	serviceValuesSecretPrefix = "values-"
	serviceValuesSecretKey    = "values.yaml"
)

func (r *DeploymentSubroutine) getServiceValues(ctx context.Context, namespace, serviceName string) (map[string]any, error) {
	key := types.NamespacedName{Namespace: namespace, Name: serviceValuesSecretPrefix + serviceName}
	secret := &corev1.Secret{}
	if err := r.clientRuntime.Get(ctx, key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			// Manual installations can use chart defaults or spec.Values alone.
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("failed to read service values Secret %s/%s: %w", key.Namespace, key.Name, err)
	}
	if secret.Labels[ServiceValuesSecretLabel] != "true" {
		return map[string]any{}, nil
	}
	payload, ok := secret.Data[serviceValuesSecretKey]
	if !ok {
		return nil, fmt.Errorf("invalid service values Secret %s key %s: required key is missing", key, serviceValuesSecretKey)
	}
	var values map[string]any
	if err := yaml.Unmarshal(payload, &values); err != nil {
		// Parser errors can contain Secret values; report only object context.
		return nil, fmt.Errorf("invalid service values Secret %s key %s: must contain a valid YAML mapping", key, serviceValuesSecretKey)
	}
	if values == nil {
		return nil, fmt.Errorf("invalid service values Secret %s key %s: must contain a YAML mapping; use {} for empty values", key, serviceValuesSecretKey)
	}
	return values, nil
}

func (r *DeploymentSubroutine) loadComponentServiceValues(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, services, overrides, templateData map[string]any) error {
	for name := range overrides {
		if _, exists := services[name]; !exists {
			services[name] = map[string]any{}
		}
	}
	for name, raw := range services {
		service, ok := raw.(map[string]any)
		if !ok || service == nil {
			// Preserve the existing validation of malformed service metadata.
			continue
		}
		values, err := r.getServiceValues(ctx, inst.Namespace, name)
		if err != nil {
			return err
		}
		rendered, err := renderTemplatesInValue(values, templateData)
		if err != nil {
			return fmt.Errorf("failed to render service values Secret %s/%s: %w", inst.Namespace, serviceValuesSecretPrefix+name, err)
		}
		service["values"] = rendered
	}
	return nil
}
