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

// Package pmopenfgaoperator holds what pm-openfga-operator needs inside kcp.
package pmopenfgaoperator

import (
	"embed"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed base manifests init
var files embed.FS

// CoreModule is the OpenFGA authorization model every organization's store
// starts from, unless the operator is given another one (--core-module-path).
//
//go:embed coremodule.fga
var CoreModule string

// Name is the name of the component.
const Name = "pm-openfga-operator"

// Component is the pm-openfga-operator, the relationship-based
// authorization of Platform Mesh.
//
// Always there: the schemas of its APIs and the WorkspaceType openfga, whose
// initializer and terminator the operator serves.
//
// When switched on: the fga, openfga, provider-fga and provider-openfga
// APIExports with their endpoint slices and bindings, the Store of
// :root:orgs, and organizations and accounts that wait for the operator
// because their types extend openfga.
//
// The permission claims need "apiExportRootTenancyKcpIoIdentityHash".
var Component = pmbootstrap.Component{
	Name:      Name,
	Base:      pmbootstrap.MustSub(files, "base"),
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	Init:      pmbootstrap.MustSub(files, "init"),
	WorkspaceTypes: map[string]pmbootstrap.WorkspaceTypePatch{
		"org":     {Extend: []pmbootstrap.TypeReference{{Name: "openfga", Path: pmbootstrap.RootWorkspace}}},
		"account": {Extend: []pmbootstrap.TypeReference{{Name: "openfga", Path: pmbootstrap.RootWorkspace}}},
		// The provider Accounts of the organizations get the tuples of their
		// owner like accounts; the workspaces in root:providers pass the
		// initializer without tuples.
		"provider": {Extend: []pmbootstrap.TypeReference{{Name: "openfga", Path: pmbootstrap.RootWorkspace}}, DefaultAPIBindings: []pmbootstrap.ExportReference{
			{Export: "provider-fga.platform-mesh.io", Path: pmbootstrap.SystemWorkspace},
			{Export: "provider-openfga.platform-mesh.io", Path: pmbootstrap.SystemWorkspace},
		}},
	},
}
