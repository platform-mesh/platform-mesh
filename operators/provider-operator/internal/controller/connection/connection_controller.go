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

// Package connection holds the Connection controller. It delivers a
// Connection's kubeconfig to the remote providers agent server, delivers it
// again periodically, and removes it when the Connection is deleted.
package connection

import (
	"context"
	"errors"
	"fmt"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/provider-operator/pkg/config"

	"k8s.io/apimachinery/pkg/api/equality"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const (
	// ControllerName names the controller in logs and metrics.
	ControllerName = "connection"

	// finalizer gives provider-operator one chance to ask the remote providers
	// agent server to remove what was delivered for a Connection before it
	// goes away. It never waits for that to succeed.
	finalizer = "providers.platform-mesh.io/connection"
)

// Controller reconciles Connections in the workspaces exposed by the
// connections.providers.platform-mesh.io APIExportEndpointSlice.
type Controller struct {
	mgr         mcmanager.Manager
	reconcilers []reconciler
}

// NewController builds the Connection controller.
func NewController(mgr mcmanager.Manager, cfg *config.ConnectionConfig) (*Controller, error) {
	httpClient, err := newHTTPClient(cfg.ServerCADir, cfg.AllowPrivateAddresses)
	if err != nil {
		return nil, err
	}
	return &Controller{
		mgr:         mgr,
		reconcilers: newReconcilers(mgr, cfg, httpClient),
	}, nil
}

// SetupWithManager registers the Connection controller on mgr.
func (c *Controller) SetupWithManager(mgr mcmanager.Manager, commonCfg *pmconfig.CommonServiceConfig) error {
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
		WithOptions(controller.TypedOptions[mcreconcile.Request]{
			MaxConcurrentReconciles: commonCfg.MaxConcurrentReconciles,
		}).
		Complete(c)
}

// Reconcile reads the Connection, runs the reconcilers on a copy and writes back
// what they changed: finalizers first, then status.
func (c *Controller) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	// The delivery step resolves the cluster from ctx, so it keeps the
	// multi-provider's prefixed name.
	ctx = mccontext.WithCluster(ctx, req.ClusterName)
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("controller", ControllerName)
	ctx = logger.SetLoggerInContext(ctx, log)

	userCluster, err := c.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get cluster %q: %w", req.ClusterName, err)
	}
	cl := userCluster.GetClient()

	conn := &pmprovidersv1alpha1.Connection{}
	if err := cl.Get(ctx, req.NamespacedName, conn); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	old := conn.DeepCopy()

	result, reconcileErr := c.reconcile(ctx, cl, conn)
	conn.Status.ObservedGeneration = conn.Generation

	if err := commit(ctx, cl, old, conn); err != nil {
		return ctrl.Result{}, errors.Join(reconcileErr, err)
	}
	if reconcileErr != nil {
		return ctrl.Result{}, reconcileErr
	}
	return result, nil
}

// commit patches the finalizers and the status of conn if they differ from old.
func commit(ctx context.Context, cl ctrlruntimeclient.Client, old, conn *pmprovidersv1alpha1.Connection) error {
	if !equality.Semantic.DeepEqual(old.Finalizers, conn.Finalizers) {
		// The finalizer list is replaced as a whole, so guard it with the resourceVersion.
		patch := ctrlruntimeclient.MergeFromWithOptions(old, ctrlruntimeclient.MergeFromWithOptimisticLock{})
		if err := cl.Patch(ctx, conn.DeepCopy(), patch); err != nil {
			return fmt.Errorf("patch Connection finalizers: %w", err)
		}
		if !conn.DeletionTimestamp.IsZero() && len(conn.Finalizers) == 0 {
			// The Connection is gone.
			return nil
		}
	}

	if !equality.Semantic.DeepEqual(old.Status, conn.Status) {
		base := conn.DeepCopy()
		base.Status = old.Status
		if err := cl.Status().Patch(ctx, conn.DeepCopy(), ctrlruntimeclient.MergeFrom(base)); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return fmt.Errorf("patch Connection status: %w", err)
		}
	}
	return nil
}
