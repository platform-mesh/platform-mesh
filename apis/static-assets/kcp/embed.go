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

// Package kcp holds the manifest tree of Platform Mesh inside kcp: the
// workspaces and WorkspaceTypes of the platform itself (Platform), and the
// tree of a whole installation (Tree), which adds what the components in
// static-assets/components bring.
package kcp

import (
	"embed"
	"io/fs"

	"go.platform-mesh.io/apis/static-assets/components"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

// Platform holds the manifests no component owns: the workspaces
// :root:platform-mesh-system, :root:orgs and :root:providers, the
// WorkspaceTypes of organizations, accounts and providers, the
// system.platform-mesh.io APIExport, and what manages the APIBindings of
// workspaces: the bindings.core.platform-mesh.io APIExport, the WorkspaceType
// bindings and the APIBindingRules no component owns. The files in this directory target the
// root workspace, each NN-<name> subdirectory targets the workspace <name>
// and is applied in NN order (see pmbootstrap.ApplyTree).
//
//go:embed *.yaml */*.yaml
var Platform embed.FS

// Tree returns the manifest tree of an installation: Platform and every
// component of static-assets/components, those for which enabled returns
// false left switched off (see pmbootstrap.Compose). A nil enabled switches
// every component on.
func Tree(enabled func(component string) bool) (fs.FS, error) {
	return pmbootstrap.Compose(Platform, components.All(), enabled)
}

// WiringTree is the part of Tree that still takes kcp admin when the
// components install their own objects (componentsInit). Each switched-on
// component brings only its Base, Manifests and WorkspaceTypes patches, not
// its Init: the component applies its Init itself, from its init container,
// with a kubeconfig that is admin of root:platform-mesh-system only. The
// platform-mesh-operator applies WiringTree, the components returned by
// Initializing apply the rest.
func WiringTree(enabled func(component string) bool) (fs.FS, error) {
	all := components.All()
	for i, c := range all {
		if enabled == nil || enabled(c.Name) {
			all[i] = c.Wiring()
		}
	}
	return pmbootstrap.Compose(Platform, all, enabled)
}

// Initializing returns the switched-on components that install objects of
// their own.
func Initializing(enabled func(component string) bool) []pmbootstrap.Component {
	var out []pmbootstrap.Component
	for _, c := range components.All() {
		if (enabled == nil || enabled(c.Name)) && c.HasInit() {
			out = append(out, c)
		}
	}
	return out
}

// Resources is the tree of an installation with its defaults: every
// component but the terminal-controller-manager.
var Resources = mustTree(func(component string) bool { return component != terminalcontrollermanager.Name })

func mustTree(enabled func(component string) bool) fs.FS {
	tree, err := Tree(enabled)
	if err != nil {
		panic(err)
	}
	return tree
}
