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

// Package components lists the Platform Mesh components that install
// something into kcp. Each one lives in a package of its own below this
// one, with its manifests next to its pmbootstrap.Component.
package components

import (
	accountoperator "go.platform-mesh.io/apis/static-assets/components/account-operator"
	extensionmanageroperator "go.platform-mesh.io/apis/static-assets/components/extension-manager-operator"
	iamui "go.platform-mesh.io/apis/static-assets/components/iam-ui"
	marketplaceui "go.platform-mesh.io/apis/static-assets/components/marketplace-ui"
	pmauthenticationoperator "go.platform-mesh.io/apis/static-assets/components/pm-authentication-operator"
	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	"go.platform-mesh.io/apis/static-assets/components/portal"
	provideroperator "go.platform-mesh.io/apis/static-assets/components/provider-operator"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

// All returns every component. The order is the order in which they add to
// the WorkspaceTypes of the platform.
func All() []pmbootstrap.Component {
	return []pmbootstrap.Component{
		accountoperator.Component,
		extensionmanageroperator.Component,
		provideroperator.Component,
		portal.Component,
		iamui.Component,
		marketplaceui.Component,
		pmopenfgaoperator.Component,
		pmkeycloakoperator.Component,
		pmauthenticationoperator.Component,
		terminalcontrollermanager.Component,
	}
}

// Get returns the component of that name.
func Get(name string) (pmbootstrap.Component, bool) {
	for _, c := range All() {
		if c.Name == name {
			return c, true
		}
	}
	return pmbootstrap.Component{}, false
}
