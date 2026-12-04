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

// Package controller holds the rights the access virtual workspace needs in
// the workspace that hosts the APIExport: a ClusterRole, which the bootstrap
// binds to the identity the server runs as. Keeping them in that workspace
// means the server never needs an admin kubeconfig.
package controller

import "embed"

// FS holds the ClusterRole.
//
//go:embed *.yaml
var FS embed.FS

// Order is the sequence the assets are applied in.
var Order = []string{
	"rbac.yaml",
}
