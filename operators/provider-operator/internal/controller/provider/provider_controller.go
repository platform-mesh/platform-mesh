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

// Package provider hosts the Provider controller. For every Provider in a workspace
// that binds providers.platform-mesh.io it creates a provider workspace under
// root:providers and writes a kubeconfig for it into the user's workspace.
package provider

import (
	"context"
	"errors"
	"fmt"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/controller/filter"
	"go.platform-mesh.io/provider-operator/internal/config"

	"k8s.io/apimachinery/pkg/api/equality"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	mcclient "github.com/kcp-dev/multicluster-provider/client"
)

const (
	// ControllerName names the controller in logs and metrics.
	ControllerName = "provider"

	// finalizer keeps a Provider until its workspace and kubeconfig Secret are deleted.
	finalizer = "providers.platform-mesh.io/provider"
)

// legacyFinalizers were set by platform-mesh-operator's Provider controller. The
// controller replaces them with finalizer.
var legacyFinalizers = []string{
	"providers.platform-mesh.io/provider-workspace",
	"providers.platform-mesh.io/scoped-kubeconfig",
}

// DefaultProvidersWorkspace is the parent of all provider workspaces.
var DefaultProvidersWorkspace = logicalcluster.NewPath("root:providers")

// Options configures the Provider controller.
type Options struct {
	// ProvidersWorkspace is the parent of the provider workspaces.
	ProvidersWorkspace logicalcluster.Path
	// FrontProxyURL is the kcp base URL written into provider kubeconfigs.
	FrontProxyURL string
	// TokenExpiration is the requested lifetime of provider kubeconfig tokens.
	TokenExpiration time.Duration

	MaxConcurrentReconciles int
	// DebugLabelValue restricts reconciliation to labelled objects, see golang-commons filter.
	DebugLabelValue string
}

// Controller reconciles Providers in the workspaces exposed by the providers
// APIExportEndpointSlice.
type Controller struct {
	mgr         mcmanager.Manager
	opts        Options
	reconcilers []reconciler
}

// NewController returns a Provider controller.
//
// kcpAdminClient is an admin client that is able to manage workspaces under root:providers.
//
// TODO: switch away from using an admin client.
func NewController(mgr mcmanager.Manager, kcpAdminClient mcclient.ClusterClient, opts Options) (*Controller, error) {
	if opts.ProvidersWorkspace.Empty() {
		opts.ProvidersWorkspace = DefaultProvidersWorkspace
	}
	if opts.FrontProxyURL == "" {
		return nil, errors.New("KubeconfigServerURL is required")
	}
	if opts.TokenExpiration <= 0 {
		return nil, errors.New("TokenExpiration must be positive")
	}
	return &Controller{
		mgr:         mgr,
		opts:        opts,
		reconcilers: newReconcilers(kcpAdminClient, opts, mintToken, time.Now),
	}, nil
}

// SetupWithManager registers the controller with mgr.
func (c *Controller) SetupWithManager(mgr mcmanager.Manager) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named(ControllerName).
		// Providers live in users' workspaces that bind the providers APIExport, never
		// in the workspace the manager's own config points at, nor in the clusters of
		// the other APIExports in the multi-provider, which don't serve them.
		For(&pmprovidersv1alpha1.Provider{},
			mcbuilder.WithEngageWithLocalCluster(false),
			mcbuilder.WithEngageWithProviderClusters(true),
			mcbuilder.WithClusterFilter(func(name multicluster.ClusterName, _ cluster.Cluster) bool {
				return config.IsProviderCluster(name, config.ProvidersProviderName)
			}),
		).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{
			MaxConcurrentReconciles: c.opts.MaxConcurrentReconciles,
		}).
		WithEventFilter(filter.DebugResourcesBehaviourPredicate(c.opts.DebugLabelValue)).
		Complete(c)
}

// Reconcile reads the Provider, runs the reconcilers on a copy and writes back what
// they changed: finalizers first, then status.
func (c *Controller) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	// The reconcilers read the logical cluster of the user's workspace from ctx and
	// name the provider workspace after it, so it must not carry the multi-provider
	// prefix.
	ctx = mccontext.WithCluster(ctx, multicluster.ClusterName(config.LogicalClusterName(req.ClusterName)))

	userCluster, err := c.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get cluster %q: %w", req.ClusterName, err)
	}
	cl := userCluster.GetClient()

	provider := &pmprovidersv1alpha1.Provider{}
	if err := cl.Get(ctx, req.NamespacedName, provider); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	old := provider.DeepCopy()

	result, reconcileErr := c.reconcile(ctx, cl, provider)

	if err := commit(ctx, cl, old, provider); err != nil {
		return ctrl.Result{}, errors.Join(reconcileErr, err)
	}
	if reconcileErr != nil {
		return ctrl.Result{}, reconcileErr
	}
	return result, nil
}

// commit patches the finalizers and the status of provider if they differ from old.
func commit(ctx context.Context, cl ctrlruntimeclient.Client, old, provider *pmprovidersv1alpha1.Provider) error {
	if !equality.Semantic.DeepEqual(old.Finalizers, provider.Finalizers) {
		// The finalizer list is replaced as a whole, so guard it with the resourceVersion.
		patch := ctrlruntimeclient.MergeFromWithOptions(old, ctrlruntimeclient.MergeFromWithOptimisticLock{})
		if err := cl.Patch(ctx, provider.DeepCopy(), patch); err != nil {
			return fmt.Errorf("patch Provider finalizers: %w", err)
		}
		if !provider.DeletionTimestamp.IsZero() && len(provider.Finalizers) == 0 {
			// The Provider is gone.
			return nil
		}
	}

	if !equality.Semantic.DeepEqual(old.Status, provider.Status) {
		base := provider.DeepCopy()
		base.Status = old.Status
		if err := cl.Status().Patch(ctx, provider.DeepCopy(), ctrlruntimeclient.MergeFrom(base)); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return fmt.Errorf("patch Provider status: %w", err)
		}
	}
	return nil
}
