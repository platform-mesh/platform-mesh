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

package tenantconnection

import (
	"context"
	"slices"
	"time"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
)

// result tells the reconciler sequence whether to go on, and when to reconcile again.
type result struct {
	// stop skips the remaining reconcilers.
	stop bool
	// requeueAfter asks for another reconciliation after this long; zero asks for none.
	requeueAfter time.Duration
}

// reconciler is one step of the TenantConnection reconciliation. It changes
// tenantConn in memory; Reconcile writes the finalizers and the status back. A
// step that changes finalizers must stop the sequence, so that they are persisted
// before anything else happens. Every step handles deletion itself: on deletion
// the steps run in reverse order.
//
// secret is the TenantConnection's kubeconfig Secret, nil if there is none.
type reconciler interface {
	reconcile(ctx context.Context, tenantConn *remotev1alpha1.TenantConnection, secret *corev1.Secret) (result, error)
}

// reconcilers returns the steps in creation order.
func (r *Reconciler) reconcilers() []reconciler {
	return []reconciler{
		&finalizerReconciler{},
		&secretReconciler{client: r.Client},
		&renewalReconciler{
			client:                   r.Client,
			ttl:                      r.ttl(),
			renewalThresholdFraction: r.renewalThresholdFraction(),
			allowPrivateAddresses:    r.AllowPrivateKCPAddresses,
			mintSAToken:              mintSAToken,
		},
	}
}

// reconcile runs the reconcilers in order, in reverse order on deletion, until one
// stops or fails.
func (r *Reconciler) reconcile(ctx context.Context, tenantConn *remotev1alpha1.TenantConnection, secret *corev1.Secret) (ctrl.Result, error) {
	reconcilers := r.reconcilers()
	if !tenantConn.DeletionTimestamp.IsZero() {
		slices.Reverse(reconcilers)
	}

	var requeueAfter time.Duration
	for _, step := range reconcilers {
		res, err := step.reconcile(ctx, tenantConn, secret)
		requeueAfter = earliest(requeueAfter, res.requeueAfter)
		if err != nil {
			return ctrl.Result{}, err
		}
		if res.stop {
			break
		}
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// earliest returns the shorter of two requeue delays, where zero means no
// requeue.
func earliest(a, b time.Duration) time.Duration {
	switch {
	case a == 0:
		return b
	case b == 0:
		return a
	default:
		return min(a, b)
	}
}
