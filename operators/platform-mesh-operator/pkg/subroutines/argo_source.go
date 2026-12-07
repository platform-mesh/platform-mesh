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

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ArgoChartSource returns the mutable chart source. Multi-source templates keep
// the chart first and values-only Git references after it.
func ArgoChartSource(obj map[string]any) (map[string]any, error) {
	spec, ok := obj["spec"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("argo application has no spec")
	}
	if sources, found := spec["sources"]; found {
		list, ok := sources.([]any)
		if !ok || len(list) == 0 {
			return nil, fmt.Errorf("argo application sources must be a nonempty list")
		}
		source, ok := list[0].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("argo application chart source must be an object")
		}
		return source, nil
	}
	source, ok := spec["source"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("argo application has no chart source")
	}
	return source, nil
}

// SetArgoImageValues updates only operator-owned values, preserving developer
// helm.values and Git sources in the native references mode.
func SetArgoImageValues(obj map[string]any, versions []ImageVersion) error {
	source, err := ArgoChartSource(obj)
	if err != nil {
		return err
	}
	helm, ok := source["helm"].(map[string]any)
	if !ok {
		helm = map[string]any{}
		source["helm"] = helm
	}
	_, multi := obj["spec"].(map[string]any)["sources"]
	_, structured := helm["valuesObject"]
	_, files := helm["valueFiles"]
	if multi || structured || files {
		for _, version := range versions {
			path := append([]string{"valuesObject"}, SplitPath(version.Path)...)
			if err := unstructured.SetNestedField(helm, version.Version, path...); err != nil {
				return fmt.Errorf("setting Argo image at %s: %w", version.Path, err)
			}
		}
		return nil
	}
	values, _ := helm["values"].(string)
	updated, err := SetHelmValues(values, versions)
	if err != nil {
		return err
	}
	helm["values"] = updated
	return nil
}
