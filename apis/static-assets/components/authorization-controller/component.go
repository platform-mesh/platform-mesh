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

// Package authorizationcontroller holds the APIExport used to manage role bindings.
package authorizationcontroller

import (
	"embed"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed manifests
var files embed.FS

const Name = "authorization-controller"

var binding = pmbootstrap.ExportReference{Export: pmauthorization.GroupName, Path: pmbootstrap.SystemWorkspace}

// Component makes labelled role bindings available through an APIExport virtual workspace.
var Component = pmbootstrap.Component{
	Name:      Name,
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	WorkspaceTypes: map[string]pmbootstrap.WorkspaceTypePatch{
		"orgs":     {DefaultAPIBindings: []pmbootstrap.ExportReference{binding}},
		"org":      {DefaultAPIBindings: []pmbootstrap.ExportReference{binding}},
		"account":  {DefaultAPIBindings: []pmbootstrap.ExportReference{binding}},
		"provider": {DefaultAPIBindings: []pmbootstrap.ExportReference{binding}},
	},
}
