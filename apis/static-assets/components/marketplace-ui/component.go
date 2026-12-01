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

// Package marketplaceui holds what marketplace-ui needs inside kcp.
package marketplaceui

import (
	"embed"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed manifests
var files embed.FS

// Name is the name of the component.
const Name = "marketplace-ui"

// Component is the marketplace micro frontend: its ContentConfigurations.
// They need "baseDomainPort", the host[:port] browsers reach the portal at.
var Component = pmbootstrap.Component{
	Name:      Name,
	Manifests: pmbootstrap.MustSub(files, "manifests"),
}
