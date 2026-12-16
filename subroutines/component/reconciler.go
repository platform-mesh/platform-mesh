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

// Package component runs the part of a component (an operator other than the
// owner of an object) in the life of an object it does not own, such as the
// Account: the component keeps a finalizer of its own on the object, runs its
// subroutines, and reports how far it got in a condition of its own. The
// owner of the object decides with that condition when the object is ready.
//
// It is what a workspace initializer and terminator were, moved onto the
// object the workspace is created for: the component's work shows on the
// object, and deleting the object waits for its cleanup.
package component

import (
	"context"
	"fmt"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/conditions"
)

// Object is an object a component works for: it has status conditions.
type Object interface {
	ctrlruntimeclient.Object
	conditions.ConditionAccessor
}

// Target is what the subroutines run on for an object.
type Target struct {
	// Object is passed to the subroutines in place of the object, such as a
	// stand-in for the LogicalCluster of the Account's workspace.
	Object ctrlruntimeclient.Object
	// Cluster is set in the context of the subroutines (mccontext), such as
	// the cluster of the Account's workspace. Empty: the cluster of the
	// object.
	Cluster multicluster.ClusterName
	// Ready says whether the subroutines can run. Until then the condition
	// is False with Reason as its reason.
	Ready  bool
	Reason string
}

// Options configure a Reconciler.
type Options struct {
	// Finalizer is the component's finalizer on the object.
	Finalizer string
	// ConditionType is the component's condition on the object.
	ConditionType string
	// NewObject returns an empty object of the kind reconciled.
	NewObject func() Object
	// Applies reports whether the component works for the object at all;
	// objects it does not apply to are left alone.
	Applies func(obj Object) bool
	// Target returns what the subroutines run on for the object, read
	// with cl, the client of the object's cluster.
	Target func(ctx context.Context, cl ctrlruntimeclient.Client, cluster multicluster.ClusterName, obj Object) (Target, error)
	// Subroutines are processed in order and terminated in reverse order.
	// Those that are Processors run while the object lives, those that are
	// Terminators when it is deleted.
	Subroutines []subroutines.Subroutine
	// PrepareContext, if set, prepares the context the subroutines run in,
	// such as with a logger.
	PrepareContext func(ctx context.Context) context.Context
	// RequeueAfter is how long to wait for what the object waits on.
	// Default 5s.
	RequeueAfter time.Duration
}

// Reconciler reconciles objects for a component.
type Reconciler struct {
	mgr  mcmanager.Manager
	opts Options
}

// New returns a Reconciler.
func New(mgr mcmanager.Manager, opts Options) *Reconciler {
	if opts.RequeueAfter == 0 {
		opts.RequeueAfter = 5 * time.Second
	}
	return &Reconciler{mgr: mgr, opts: opts}
}

// Reconcile implements mcreconcile.Reconciler.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cluster, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	cl := cluster.GetClient()
	obj := r.opts.NewObject()
	if err := cl.Get(ctx, req.NamespacedName, obj); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	if !r.opts.Applies(obj) {
		return ctrl.Result{}, nil
	}

	target, err := r.opts.Target(ctx, cl, req.ClusterName, obj)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("finding what to work on: %w", err)
	}
	ctx = mccontext.WithCluster(ctx, req.ClusterName)
	if target.Cluster != "" {
		ctx = mccontext.WithCluster(ctx, target.Cluster)
	}
	if r.opts.PrepareContext != nil {
		ctx = r.opts.PrepareContext(ctx)
	}

	if !obj.GetDeletionTimestamp().IsZero() {
		return r.terminate(ctx, cl, obj, target)
	}
	return r.process(ctx, cl, obj, target)
}

func (r *Reconciler) process(ctx context.Context, cl ctrlruntimeclient.Client, obj Object, target Target) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(obj, r.opts.Finalizer) {
		patch := ctrlruntimeclient.MergeFromWithOptions(obj.DeepCopyObject().(Object), ctrlruntimeclient.MergeFromWithOptimisticLock{})
		controllerutil.AddFinalizer(obj, r.opts.Finalizer)
		if err := cl.Patch(ctx, obj, patch); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer %s: %w", r.opts.Finalizer, err)
		}
	}

	if !target.Ready {
		return r.report(ctx, cl, obj, metav1.ConditionFalse, "Waiting", target.Reason, r.opts.RequeueAfter)
	}
	for _, s := range r.opts.Subroutines {
		p, ok := s.(subroutines.Processor)
		if !ok {
			continue
		}
		res, err := p.Process(ctx, target.Object.DeepCopyObject().(ctrlruntimeclient.Object))
		if err != nil {
			if _, reportErr := r.report(ctx, cl, obj, metav1.ConditionFalse, "Error", fmt.Sprintf("%s: %v", s.GetName(), err), 0); reportErr != nil {
				return ctrl.Result{}, reportErr
			}
			return ctrl.Result{}, err
		}
		if !res.IsContinue() {
			return r.report(ctx, cl, obj, metav1.ConditionFalse, "Progressing", fmt.Sprintf("%s: %s", s.GetName(), res.Message()), requeue(res, r.opts.RequeueAfter))
		}
	}
	return r.report(ctx, cl, obj, metav1.ConditionTrue, "Complete", "", 0)
}

func (r *Reconciler) terminate(ctx context.Context, cl ctrlruntimeclient.Client, obj Object, target Target) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(obj, r.opts.Finalizer) {
		return ctrl.Result{}, nil
	}
	for _, s := range slices.Backward(r.opts.Subroutines) {
		t, ok := s.(subroutines.Terminator)
		if !ok {
			continue
		}
		res, err := t.Terminate(ctx, target.Object.DeepCopyObject().(ctrlruntimeclient.Object))
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("%s: %w", s.GetName(), err)
		}
		if !res.IsContinue() {
			return ctrl.Result{RequeueAfter: requeue(res, r.opts.RequeueAfter)}, nil
		}
	}
	patch := ctrlruntimeclient.MergeFromWithOptions(obj.DeepCopyObject().(Object), ctrlruntimeclient.MergeFromWithOptimisticLock{})
	controllerutil.RemoveFinalizer(obj, r.opts.Finalizer)
	if err := cl.Patch(ctx, obj, patch); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("removing finalizer %s: %w", r.opts.Finalizer, err)
	}
	return ctrl.Result{}, nil
}

// report sets the component's condition on the object, unless it holds it
// already. The status patch carries the resourceVersion, so it never drops a
// condition another writer set in the meantime: it fails, and is retried.
func (r *Reconciler) report(ctx context.Context, cl ctrlruntimeclient.Client, obj Object, status metav1.ConditionStatus, reason, message string, after time.Duration) (ctrl.Result, error) {
	conds := obj.GetConditions()
	if c := meta.FindStatusCondition(conds, r.opts.ConditionType); c != nil && c.Status == status && c.Reason == reason && c.Message == message && c.ObservedGeneration == obj.GetGeneration() {
		return ctrl.Result{RequeueAfter: after}, nil
	}
	patch := ctrlruntimeclient.MergeFromWithOptions(obj.DeepCopyObject().(Object), ctrlruntimeclient.MergeFromWithOptimisticLock{})
	meta.SetStatusCondition(&conds, metav1.Condition{
		Type:               r.opts.ConditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: obj.GetGeneration(),
	})
	obj.SetConditions(conds)
	if err := cl.Status().Patch(ctx, obj, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("setting condition %s: %w", r.opts.ConditionType, err)
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

func requeue(res subroutines.Result, def time.Duration) time.Duration {
	if d := res.Requeue(); d > 0 {
		return d
	}
	return def
}
