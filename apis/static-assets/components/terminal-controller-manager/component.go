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

// Package terminalcontrollermanager holds what terminal-controller-manager
// needs inside kcp.
package terminalcontrollermanager

import (
	"embed"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed manifests init
var files embed.FS

// Name is the name of the component.
const Name = "terminal-controller-manager"

// Component is the terminal-controller-manager: the terminal.platform-mesh.io
// APIExport with the Terminal schema, and the APIBindingRule terminal, which
// makes organizations and accounts bind the export.
var Component = pmbootstrap.Component{
	Name:      Name,
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	Init:      pmbootstrap.MustSub(files, "init"),
}
