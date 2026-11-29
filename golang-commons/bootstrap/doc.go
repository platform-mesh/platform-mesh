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

// Package bootstrap installs what Platform Mesh components need inside kcp.
//
// A component ships its kcp manifests as a workspace tree (see ApplyTree for
// the layout) and describes itself with a Component: the tree it always
// installs, the tree it installs when it is switched on, and what it adds to
// the WorkspaceTypes of the platform. Compose turns a set of components into
// one tree, and ApplyTree applies a tree to kcp.
//
// The platform-mesh-operator, the tests and a component bootstrapping itself
// (Install) all go through this package, so they install the same objects.
package bootstrap
