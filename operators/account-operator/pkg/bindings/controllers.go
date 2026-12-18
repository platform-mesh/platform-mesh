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

package bindings

import (
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// initializingRequeue is how soon a workspace that is still being
	// initialized is looked at again: bindings bind within a second or two.
	initializingRequeue = time.Second
	// inFlightRequeue is how soon a workspace with a binding in flight is
	// looked at again once it is initialized.
	inFlightRequeue = 2 * time.Second
)

// workspaceOf returns what the rules select on for the workspace of the
// LogicalCluster. Sync adds the labels.
func workspaceOf(ctx context.Context, platform Platform, lc *kcpcorev1alpha1.LogicalCluster) (Workspace, error) {
	ws := Workspace{
		Path: lc.Annotations[kcpcore.LogicalClusterPathAnnotationKey],
		Type: lc.Annotations[kcptenancyv1alpha1.LogicalClusterTypeAnnotationKey],
	}
	if ws.Type == "" {
		return ws, nil
	}
	types, err := platform.Types(ctx, ws.Type)
	if err != nil {
		return ws, err
	}
	ws.Types = types
	return ws, nil
}

// InitializerReconciler serves the initializer of the bindings
// WorkspaceType: it holds a new workspace until it is enrolled and every
// required APIBinding is bound.
type InitializerReconciler struct {
	mgr    mcmanager.Manager
	engine *Engine
	// initializer is the initializer to remove, "root:bindings".
	initializer kcpcorev1alpha1.LogicalClusterInitializer
	// workspace returns a client of the workspace of a logical cluster. The
	// virtual workspace of the initializer serves the LogicalCluster only;
	// the APIBindings are written in the workspace itself.
	workspace func(cluster string) (ctrlruntimeclient.Client, error)
}

// Reconcile implements reconcile.TypedReconciler.
func (r *InitializerReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", req.ClusterName)
	ctx = log.IntoContext(ctx, logger)

	cl, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}
	// The workspace is seconds old: read what is there, not what a cache
	// has seen of it.
	reader := cl.GetAPIReader()

	lc := &kcpcorev1alpha1.LogicalCluster{}
	if err := reader.Get(ctx, types.NamespacedName{Name: kcpcorev1alpha1.LogicalClusterName}, lc); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	if lc.DeletionTimestamp != nil || !slices.Contains(lc.Status.Initializers, r.initializer) {
		return ctrl.Result{}, nil
	}
	// kcp creates the default APIBindings of the types of the workspace
	// under an initializer of its own. Two bindings of one export cannot
	// both bind, so wait for kcp and adopt what it created.
	if slices.Contains(lc.Status.Initializers, kcptenancyv1alpha1.WorkspaceAPIBindingsInitializer) {
		return ctrl.Result{RequeueAfter: initializingRequeue}, nil
	}

	ws, err := workspaceOf(ctx, r.engine.Platform, lc)
	if err != nil {
		return ctrl.Result{}, err
	}
	workspace, err := r.workspace(string(req.ClusterName))
	if err != nil {
		return ctrl.Result{}, err
	}
	res, err := r.engine.Sync(ctx, workspace, workspace, ws)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !res.RequiredBound || !res.Settled {
		return ctrl.Result{RequeueAfter: initializingRequeue}, nil
	}

	updated := lc.DeepCopy()
	updated.Status.Initializers = slices.DeleteFunc(updated.Status.Initializers, func(i kcpcorev1alpha1.LogicalClusterInitializer) bool {
		return i == r.initializer
	})
	if err := cl.GetClient().Status().Patch(ctx, updated, ctrlruntimeclient.MergeFrom(lc)); err != nil {
		if apierrors.IsNotFound(err) {
			// Another reconcile removed it: the workspace has left the view
			// of the initializer.
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("removing initializer %s: %w", r.initializer, err)
	}
	logger.Info("Initialized the APIBindings of the workspace", "path", ws.Path, "type", ws.Type, "bindings", len(res.Bindings))
	return ctrl.Result{}, nil
}

// SetupWithManager registers the reconciler with a manager whose provider
// serves the workspaces that carry the initializer.
func (r *InitializerReconciler) SetupWithManager(mgr mcmanager.Manager, maxConcurrent int) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named("bindings-initializer").
		For(&kcpcorev1alpha1.LogicalCluster{}).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: max(maxConcurrent, 1), SkipNameValidation: ptr.To(true)}).
		Complete(r)
}

// WorkspaceReconciler keeps the APIBindings of the enrolled workspaces what
// the rules ask for.
type WorkspaceReconciler struct {
	mgr    mcmanager.Manager
	engine *Engine
	// resync is how often a workspace is looked at when nothing in it
	// changes: that is how a changed rule reaches it.
	resync time.Duration
}

// Reconcile implements reconcile.TypedReconciler.
func (r *WorkspaceReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("cluster", req.ClusterName)
	ctx = log.IntoContext(ctx, logger)

	cl, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}
	client := cl.GetClient()

	lc := &kcpcorev1alpha1.LogicalCluster{}
	if err := client.Get(ctx, types.NamespacedName{Name: kcpcorev1alpha1.LogicalClusterName}, lc); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	if lc.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	if lc.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady {
		// Still with the initializer, which runs the same sync.
		return ctrl.Result{RequeueAfter: inFlightRequeue}, nil
	}

	ws, err := workspaceOf(ctx, r.engine.Platform, lc)
	if err != nil {
		return ctrl.Result{}, err
	}
	res, err := r.engine.Sync(ctx, client, client, ws)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !res.Settled {
		return ctrl.Result{RequeueAfter: inFlightRequeue}, nil
	}
	// What the rules ask for and is not there is a matter of the rules, see
	// the ExportsFound condition of the APIBindingRules, or of kcp, see the
	// conditions of the APIBinding.
	switch {
	case !res.RequiredBound:
		logger.Info("Required APIBindings of the workspace are not bound", "path", ws.Path, "bindings", notBound(res.Bindings, true))
	case !res.AllBound:
		logger.V(1).Info("APIBindings of the workspace are not bound", "path", ws.Path, "bindings", notBound(res.Bindings, false))
	}
	return ctrl.Result{RequeueAfter: r.resync}, nil
}

// notBound names the bindings that are not bound.
func notBound(bindings []ManagedBinding, requiredOnly bool) []string {
	var names []string
	for _, b := range bindings {
		if b.Phase == string(kcpapisv1alpha2.APIBindingPhaseBound) || (requiredOnly && !b.Required) {
			continue
		}
		names = append(names, fmt.Sprintf("%s:%s (%s) %s", b.Export.Path, b.Export.Name, b.Phase, b.Message))
	}
	return names
}

// SetupWithManager registers the reconciler with a manager whose provider
// serves the workspaces that bind bindings.core.platform-mesh.io.
func (r *WorkspaceReconciler) SetupWithManager(mgr mcmanager.Manager, maxConcurrent int) error {
	// Whatever changes in a workspace, it is the workspace that is synced.
	workspace := mchandler.EnqueueRequestsFromMapFunc(func(context.Context, ctrlruntimeclient.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: kcpcorev1alpha1.LogicalClusterName}}}
	})
	return mcbuilder.ControllerManagedBy(mgr).
		Named("bindings").
		For(&kcpcorev1alpha1.LogicalCluster{}).
		Watches(&kcpapisv1alpha2.APIBinding{}, workspace).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: max(maxConcurrent, 1), SkipNameValidation: ptr.To(true)}).
		Complete(r)
}
