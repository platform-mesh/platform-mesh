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

package kcpconfig

import (
	"strings"

	"k8s.io/client-go/rest"
)

// ForWorkspace copies credentials and selects a target kcp workspace.
func ForWorkspace(base *rest.Config, workspace string) *rest.Config {
	cfg := rest.CopyConfig(base)
	cfg.Host = strings.Split(cfg.Host, "/clusters/")[0] + "/clusters/" + workspace
	return cfg
}
