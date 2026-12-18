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

// Package provideroperator holds what provider-operator needs inside kcp.
package provideroperator

import (
	"embed"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed manifests
var files embed.FS

// Name is the name of the component.
const Name = "provider-operator"

// Component is the provider-operator: the providers.platform-mesh.io
// APIExport with the Provider and ProviderPermission schemas, the
// connections.providers.platform-mesh.io APIExport with the Connection schema,
// and the APIBindingRule providers, which makes provider workspaces bind the
// providers.platform-mesh.io export.
var Component = pmbootstrap.Component{
	Name:      Name,
	Manifests: pmbootstrap.MustSub(files, "manifests"),
}
