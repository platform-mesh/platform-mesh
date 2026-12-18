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

// Package extensionmanageroperator holds what extension-manager-operator needs inside kcp.
package extensionmanageroperator

import (
	"embed"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed manifests init
var files embed.FS

// Name is the name of the component.
const Name = "extension-manager-operator"

// Component is the extension-manager-operator: the ui.platform-mesh.io
// APIExport with the ContentConfiguration and ProviderMetadata schemas, bound
// in :root:platform-mesh-system, and the APIBindingRule ui, which makes
// organizations, accounts and providers bind the export.
var Component = pmbootstrap.Component{
	Name:      Name,
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	Init:      pmbootstrap.MustSub(files, "init"),
}

// Export is the name of the APIExport of the component.
const Export = "ui.platform-mesh.io"

// ContentConfigurationSchema returns the name of the APIResourceSchema of
// ContentConfigurations, which the contentconfigurations virtual workspace
// serves.
func ContentConfigurationSchema() (string, error) {
	return Component.Schema(Export, "contentconfigurations")
}
