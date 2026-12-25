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

// Package accountkinds holds the kinds of Accounts: what the workspace of an
// Account of each kind (spec.type) gets bound, and which kinds it may hold.
// The account-operator maintains the bindings from here, on new and on
// existing workspaces, instead of WorkspaceTypes writing them once at
// creation. Components add their exports to kinds
// (pmbootstrap.Component.AccountKinds).
package accountkinds

import (
	"slices"

	"go.platform-mesh.io/apis/static-assets/components"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

// Kind is what an Account of a kind gets.
type Kind struct {
	// Exports are bound in the Account's workspace. Exports that are not
	// installed (a component that is switched off) are left out.
	Exports []pmbootstrap.ExportReference
	// Children are the kinds of Accounts the Account's workspace may hold.
	// None for a leaf.
	Children []string
}

const (
	Org      = "org"
	Account  = "account"
	Provider = "provider"
)

var (
	core     = pmbootstrap.ExportReference{Export: "core.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}
	ui       = pmbootstrap.ExportReference{Export: "ui.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}
	tenancy  = pmbootstrap.ExportReference{Export: "tenancy.kcp.io", Path: pmbootstrap.RootWorkspace}
	topology = pmbootstrap.ExportReference{Export: "topology.kcp.io", Path: pmbootstrap.RootWorkspace}
	provider = pmbootstrap.ExportReference{Export: "providers.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}
)

// Core is the export every Account's workspace is bound to when it is
// created (the one default binding of its WorkspaceType): the account-operator
// reaches the workspace through it, to bind the others.
var Core = core

// base are the kinds before the components add to them.
func base() map[string]Kind {
	return map[string]Kind{
		// Organizations and accounts hold accounts and providers.
		Org:     {Exports: []pmbootstrap.ExportReference{core, ui, tenancy, topology}, Children: []string{Account, Provider}},
		Account: {Exports: []pmbootstrap.ExportReference{core, ui, tenancy, topology}, Children: []string{Account, Provider}},
		// Providers export APIs to the other Accounts and hold none: no
		// tenancy, so their workspace serves no Workspaces.
		Provider: {Exports: []pmbootstrap.ExportReference{core, provider, ui}},
	}
}

// All returns the kinds with what every component adds.
func All() map[string]Kind {
	return Compose(components.All())
}

// Compose returns the kinds with what components add.
func Compose(cs []pmbootstrap.Component) map[string]Kind {
	kinds := base()
	for _, c := range cs {
		for name, exports := range c.AccountKinds {
			k, ok := kinds[name]
			if !ok {
				continue
			}
			for _, e := range exports {
				if !slices.Contains(k.Exports, e) {
					k.Exports = append(k.Exports, e)
				}
			}
			kinds[name] = k
		}
	}
	return kinds
}

// MayHold reports whether a workspace of the kind parent may hold an
// Account of the kind child.
func MayHold(kinds map[string]Kind, parent, child string) bool {
	k, ok := kinds[parent]
	return ok && slices.Contains(k.Children, child)
}
