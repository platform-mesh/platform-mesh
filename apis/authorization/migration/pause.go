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

// Package migration shares the temporary writer pause between pmctl and the upgraded operator.
package migration

import "reflect"

var renderer = map[string]any{"kustomize": map[string]any{"patches": []any{
	map[string]any{"target": map[string]any{"group": "apps", "version": "v1", "kind": "Deployment"},
		"patch": "- op: add\n  path: /spec/replicas\n  value: 0\n"},
}}}

// Pause appends a Flux post-renderer to a single writer release. Matching by
// kind covers shared and dedicated operator deployments across chart versions.
func Pause(existing []any) []any {
	if Paused(existing) {
		return existing
	}
	return append(existing, renderer)
}

func Paused(renderers []any) bool {
	for _, r := range renderers {
		if reflect.DeepEqual(r, renderer) {
			return true
		}
	}
	return false
}
