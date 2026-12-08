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

package migrate

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"
)

// partitionComponentValues follows the installed HelmRelease's inputs. Existing
// inline values keep precedence; referenced values are edited in the component map.
func (e *Env) partitionComponentValues(ctx context.Context, updates map[string]any) (map[string]any, map[string]map[string]any, error) {
	inline := map[string]any{}
	components := map[string]map[string]any{}
	releases := map[string]*unstructured.Unstructured{}
	for path, value := range updates {
		parts := strings.Split(path, ".")
		if len(parts) > 4 && parts[0] == "components" && parts[1] == "services" && parts[3] == "values" {
			name := parts[2]
			hr, cached := releases[name]
			if !cached {
				var err error
				hr, err = e.dynamic.Resource(helmReleaseGVR).Namespace(e.Namespace).Get(ctx, name, metav1.GetOptions{})
				if err != nil && !apierrors.IsNotFound(err) {
					return nil, nil, fmt.Errorf("reading component HelmRelease %s: %w", name, err)
				}
				releases[name] = hr
			}
			if hr != nil {
				_, hasInline, err := unstructured.NestedFieldNoCopy(hr.Object, append([]string{"spec", "values"}, parts[4:]...)...)
				if err != nil {
					return nil, nil, fmt.Errorf("reading inline values for %s: %w", name, err)
				}
				refs, _, err := unstructured.NestedSlice(hr.Object, "spec", "valuesFrom")
				if err != nil {
					return nil, nil, fmt.Errorf("reading values references for %s: %w", name, err)
				}
				referenced := false
				for _, raw := range refs {
					ref, ok := raw.(map[string]any)
					if ok && ref["kind"] == "ConfigMap" && ref["name"] == name+"-values-override" &&
						(ref["targetPath"] == nil || ref["targetPath"] == "") &&
						(ref["valuesKey"] == nil || ref["valuesKey"] == "" || ref["valuesKey"] == "values.yaml") {
						referenced = true
					}
				}
				if referenced && !hasInline {
					if components[name] == nil {
						components[name] = map[string]any{}
					}
					components[name][strings.Join(parts[4:], ".")] = value
					continue
				}
			}
		}
		inline[path] = value
	}
	return inline, components, nil
}

// componentMapValue reads the whole-map valuesFrom contract when the requested
// field is not operator-enforced inline. Migration checks need the actual input
// even after the profile stops carrying chart values.
func (e *Env) componentMapValue(ctx context.Context, hr *unstructured.Unstructured, path ...string) (any, bool, error) {
	refs, _, err := unstructured.NestedSlice(hr.Object, "spec", "valuesFrom")
	if err != nil {
		return nil, false, err
	}
	if len(refs) == 0 {
		return nil, false, nil
	}
	if len(refs) != 1 {
		return nil, false, fmt.Errorf("migration expects one component ConfigMap reference")
	}
	raw, ok := refs[0].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("invalid component valuesFrom entry")
	}
	var ref struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		ValuesKey  string `json:"valuesKey"`
		Optional   bool   `json:"optional"`
		TargetPath string `json:"targetPath"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &ref); err != nil {
		return nil, false, fmt.Errorf("invalid component reference: %w", err)
	}
	if ref.Kind != "ConfigMap" || ref.TargetPath != "" {
		return nil, false, fmt.Errorf("migration supports whole-map ConfigMap values references")
	}
	if ref.ValuesKey == "" {
		ref.ValuesKey = "values.yaml"
	}
	cm, err := e.kube.CoreV1().ConfigMaps(hr.GetNamespace()).Get(ctx, ref.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) && ref.Optional {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading component values map %s: %w", ref.Name, err)
	}
	content, found := cm.Data[ref.ValuesKey]
	if !found {
		return nil, false, fmt.Errorf("component map %s has no %s key", ref.Name, ref.ValuesKey)
	}
	var values map[string]any
	if err := yaml.Unmarshal([]byte(content), &values); err != nil {
		return nil, false, fmt.Errorf("reading component values YAML: %w", err)
	}
	return unstructured.NestedFieldNoCopy(values, path...)
}
