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

// Package connection hosts the Connection controller — setup wiring
// plus the Reconciler that delivers a Connection's kubeconfig to remote
// providers agent servers, re-delivers it periodically, and removes it
// when the Connection is deleted.
package connection

import (
	"fmt"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/controller/lifecycle/ratelimiter"
	"go.platform-mesh.io/provider-operator/internal/config"

	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

// ControllerName is the stable identifier used for the Connection
// controller's metrics and leader-election keys.
const ControllerName = "Connection"

// Controller wires the Connection Reconciler into a multi-cluster
// manager, engaging the clusters of the
// connections.providers.platform-mesh.io apiexport provider.
type Controller struct {
	reconciler  *Reconciler
	rateLimiter workqueue.TypedRateLimiter[mcreconcile.Request]
}

// NewController builds a Controller with production defaults. Tests
// that need to override the Reconciler's HTTP client or SA-token
// minter can reach through Reconciler() after construction.
func NewController(mgr mcmanager.Manager, cfg *config.ConnectionConfig) (*Controller, error) {
	rl, err := ratelimiter.NewStaticThenExponentialRateLimiter[mcreconcile.Request](ratelimiter.NewConfig())
	if err != nil {
		return nil, fmt.Errorf("creating rate limiter: %w", err)
	}
	return &Controller{
		reconciler:  NewReconciler(mgr, cfg),
		rateLimiter: rl,
	}, nil
}

// Reconciler returns the underlying Reconciler so callers (tests,
// embedding operators) can tweak injectable dependencies.
func (c *Controller) Reconciler() *Reconciler {
	return c.reconciler
}

// SetupWithManager registers the Connection controller on mgr.
func (c *Controller) SetupWithManager(mgr mcmanager.Manager, commonCfg *pmconfig.CommonServiceConfig, eventPredicates ...predicate.Predicate) error {
	opts := controller.TypedOptions[mcreconcile.Request]{
		MaxConcurrentReconciles: commonCfg.MaxConcurrentReconciles,
		RateLimiter:             c.rateLimiter,
	}
	return mcbuilder.ControllerManagedBy(mgr).
		Named(ControllerName).
		// Connections live in kcp workspaces bound to the
		// connections.providers.platform-mesh.io APIExport, reached through its
		// provider in the multi-provider; never the local runtime cluster, and
		// never the clusters of the other APIExports, which don't serve them.
		For(&pmprovidersv1alpha1.Connection{},
			mcbuilder.WithEngageWithLocalCluster(false),
			mcbuilder.WithEngageWithProviderClusters(true),
			mcbuilder.WithClusterFilter(func(name multicluster.ClusterName, _ cluster.Cluster) bool {
				return config.IsProviderCluster(name, config.ConnectionsProviderName)
			}),
			// Only spec changes and deletion (both bump generation)
			// trigger a delivery. Status updates must not: every
			// reconcile delivers, and a failure message that changes per
			// attempt would otherwise skip the retry delay. Periodic
			// re-delivery comes from RequeueAfter.
			mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{}),
		).
		WithOptions(opts).
		Complete(c.reconciler)
}
