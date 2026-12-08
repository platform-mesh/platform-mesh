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

package authz

import (
	"context"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ClientFor returns a client for one logical workspace, addressed by path or
// logical cluster name.
type ClientFor func(string) (ctrlruntimeclient.Client, error)

// Workspaces hands out per-workspace clients, one per APIExport virtual
// workspace. The projector holds no kcp admin credentials: each client reaches
// only what its export serves or claims in workspaces that bind it.
type Workspaces struct {
	// Authorization serves the export's claimed, labelled ClusterRoles and
	// ClusterRoleBindings (read-write).
	Authorization ClientFor
	// System serves APIExportPolicies (read-write).
	System ClientFor
	// Core serves AccountInfos and its claimed APIBindings and
	// APIResourceSchemas (read-only).
	Core ClientFor
	// Providers serves ProviderPermissions (read-only).
	Providers ClientFor
}

// Lister lists objects across all workspaces an export reaches. The aggregate
// cache of an APIExport provider satisfies it.
type Lister interface {
	List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error
}
