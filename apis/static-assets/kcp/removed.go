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

package kcp

import (
	"regexp"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

// Removed are the objects earlier releases applied that Platform no longer
// holds. The installers delete them after applying the tree (see
// pmbootstrap.Remove).
//
// Add an entry whenever a manifest is deleted from the tree, and never take
// one out: an installation keeps what any release before left behind, however
// many upgrades ago (26.11 did not remove what 26.10 dropped, so every
// installation that came from 26.10 still has it).
var Removed = []pmbootstrap.Removal{
	{
		// 26.10: the initializer and terminator type of the security-operator,
		// extended by root:org and root:account. root:openfga replaced it in
		// 26.11; the openfga-apigroup-split migration hands the terminators of
		// existing workspaces over. No workspace is of this type.
		APIVersion: "tenancy.kcp.io/v1alpha1",
		Kind:       "WorkspaceType",
		Workspace:  "root",
		Name:       "security",
	},
	{
		// 26.10: CRDs of the kcp init-agent, which nothing used.
		APIVersion: "apiextensions.k8s.io/v1",
		Kind:       "CustomResourceDefinition",
		Workspace:  "root:platform-mesh-system",
		Name:       "inittargets.initialization.kcp.io",
	},
	{
		APIVersion: "apiextensions.k8s.io/v1",
		Kind:       "CustomResourceDefinition",
		Workspace:  "root:platform-mesh-system",
		Name:       "inittemplates.initialization.kcp.io",
	},
	{
		// root:providers is universal now. Installations that created it as
		// "providers" keep the type for as long as that workspace is of it.
		APIVersion:      "tenancy.kcp.io/v1alpha1",
		Kind:            "WorkspaceType",
		Workspace:       "root",
		Name:            "providers",
		KeepWhileTypeOf: []string{"root:providers"},
	},
}

// SupersededSchemas are the APIResourceSchemas of Platform Mesh that newer
// versions replaced: the installers delete those no APIExport in
// root:platform-mesh-system serves (see pmbootstrap.RemoveSupersededSchemas).
var SupersededSchemas = pmbootstrap.SupersededSchemas{
	Workspace: "root:platform-mesh-system",
	Name:      regexp.MustCompile(`^v[0-9]{6}-[0-9a-f]+\.[a-z0-9-]+\.([a-z0-9-]+\.)*platform-mesh\.io$`),
}
