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

package policy

import (
	"context"
	"fmt"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	mcpcache "github.com/kcp-dev/multicluster-provider/pkg/cache"
	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// Reconciler keeps the RBAC in the provider workspaces in line with the Policies.
type Reconciler struct {
	policies       mcpcache.Lister
	workspaces     mcpcache.Lister
	providers      mcpcache.Lister
	providerClient func(context.Context, string) (ctrlruntimeclient.Client, error)
}

// NewReconciler takes one lister per APIExport of the marketplace: policies lists the
// Policies, workspaces the LogicalClusters, providers the RBAC in the provider workspaces.
// providerClient gives the client of one provider workspace.
func NewReconciler(
	policies, workspaces, providers mcpcache.Lister,
	providerClient func(context.Context, string) (ctrlruntimeclient.Client, error),
) *Reconciler {
	return &Reconciler{
		policies:       policies,
		workspaces:     workspaces,
		providers:      providers,
		providerClient: providerClient,
	}
}

// Reconcile is one run over all Policies and all provider workspaces.
//
// The lists come from the caches of the kcp providers.
//
// # A shard that is not connected yet is missing without an error
//
// TODO: A run right after start can delete RBAC that a follow-up run writes back.
func (r *Reconciler) Reconcile(ctx context.Context, _ mcreconcile.Request) (reconcile.Result, error) {
	var policies pmmarketplacev1alpha1.PolicyList
	if err := r.policies.List(ctx, &policies); err != nil {
		return reconcile.Result{}, fmt.Errorf("listing the Policies: %w", err)
	}
	var clusters kcpcorev1alpha1.LogicalClusterList
	if err := r.workspaces.List(ctx, &clusters); err != nil {
		return reconcile.Result{}, fmt.Errorf("listing the LogicalClusters: %w", err)
	}
	workspaces := make([]Workspace, 0, len(clusters.Items))
	for _, cluster := range clusters.Items {
		workspaces = append(workspaces, Workspace{
			Cluster: logicalcluster.From(&cluster).String(),
			Path:    cluster.Annotations[kcpcore.LogicalClusterPathAnnotationKey],
		})
	}
	if err := Apply(ctx, r.providers, r.providerClient, RBAC(policies.Items, workspaces)); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{}, nil
}
