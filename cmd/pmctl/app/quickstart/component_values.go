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
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"
)

const componentValuesKey = "values.yaml"
const componentValuesSuffix = "-values-override"

type componentHostAliases struct {
	HostAliases struct {
		Enabled bool               `json:"enabled"`
		Entries []corev1.HostAlias `json:"entries"`
	} `json:"hostAliases"`
}

// withComponentValues loads the bundled maps and fills kind's local DNS entries.
// Explicit component values are merged afterwards by withServiceValues.
func withComponentValues(values operatorValues, components []corev1.ConfigMap) (operatorValues, error) {
	if len(components) == 0 {
		return values, nil
	}
	values.ComponentValues = map[string]map[string]any{}
	for _, cm := range components {
		component := strings.TrimSuffix(cm.Name, componentValuesSuffix)
		var payload map[string]any
		if err := yaml.UnmarshalStrict([]byte(cm.Data[componentValuesKey]), &payload); err != nil {
			return values, fmt.Errorf("reading component values for %s: %w", component, err)
		}
		var aliases componentHostAliases
		if err := yaml.Unmarshal([]byte(cm.Data[componentValuesKey]), &aliases); err != nil {
			return values, fmt.Errorf("reading kind host aliases for %s: %w", component, err)
		}
		if aliases.HostAliases.Enabled && len(aliases.HostAliases.Entries) == 0 {
			aliases.HostAliases.Entries = []corev1.HostAlias{{
				IP: values.Gateway.ClusterIP,
				Hostnames: []string{
					values.Gateway.BaseDomain,
					"kcp.api." + values.Gateway.BaseDomain,
					"root.kcp." + values.Gateway.BaseDomain,
				},
			}}
			overrides, err := helmValues(aliases)
			if err != nil {
				return values, err
			}
			payload = mergeValues(payload, overrides)
		}
		values.ComponentValues[component] = payload
	}
	return values, nil
}

// componentMapsOf extracts customization ConfigMaps from the rendered YAML stream.
func componentMapsOf(manifest string) ([]corev1.ConfigMap, error) {
	var result []corev1.ConfigMap
	for doc := range strings.SplitSeq(manifest, "\n---") {
		var meta struct {
			Kind     string            `json:"kind"`
			Metadata metav1.ObjectMeta `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &meta); err != nil {
			return nil, fmt.Errorf("reading rendered manifest metadata: %w", err)
		}
		if meta.Kind != "ConfigMap" || !strings.HasSuffix(meta.Metadata.Name, componentValuesSuffix) {
			continue
		}
		var cm corev1.ConfigMap
		if err := yaml.Unmarshal([]byte(doc), &cm); err != nil {
			return nil, fmt.Errorf("reading component ConfigMap %s: %w", meta.Metadata.Name, err)
		}
		result = append(result, cm)
	}
	return result, nil
}

// createComponentValues seeds maps for a fresh installation. Already-created
// maps are left unchanged, including when retrying an interrupted installation.
func createComponentValues(ctx context.Context, kube kubernetes.Interface, components map[string]map[string]any) error {
	for name, values := range components {
		if len(values) == 0 {
			continue
		}
		payload, err := yaml.Marshal(values)
		if err != nil {
			return fmt.Errorf("encoding values for %s: %w", name, err)
		}
		cm := corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name + componentValuesSuffix,
				Namespace: namespace,
				Labels:    map[string]string{"reconcile.fluxcd.io/watch": "Enabled"},
			},
			Data: map[string]string{componentValuesKey: string(payload)},
		}
		if _, err := kube.CoreV1().ConfigMaps(namespace).Create(ctx, &cm, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating component map %s: %w", cm.Name, err)
		}
	}
	return nil
}
