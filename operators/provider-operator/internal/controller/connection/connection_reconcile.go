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

package connection

import (
	"context"
	"net/http"
	"slices"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/provider-operator/pkg/config"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
)

const (
	// Retry delays after a failed attempt.
	retryUnreachable  = 30 * time.Second
	retryRejected     = 60 * time.Second
	retryOther        = 30 * time.Second
	retrySATokenEmpty = 2 * time.Second

	// resyncInterval is how often a delivered Connection is delivered
	// again. Deliveries are idempotent; a re-delivery repairs a remote
	// copy whose SA token lapsed (Revoked) or that was removed.
	resyncInterval = 30 * time.Minute
)

// result tells the reconciler sequence whether to go on, and when to reconcile again.
type result struct {
	// stop skips the remaining reconcilers, e.g. while the token is not usable.
	stop bool
	// requeueAfter asks for another reconciliation after this long; zero asks for none.
	requeueAfter time.Duration
}

// reconciler is one step of the Connection reconciliation. It changes conn in
// memory; Reconcile writes the changes back. A step that changes finalizers must
// stop the sequence, so that they are persisted before anything is delivered.
// Every step handles deletion itself: on deletion the steps run in reverse order.
//
// cl is a client scoped to the engaged cluster (the one that has the APIBinding).
type reconciler interface {
	reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (result, error)
}

// newReconcilers returns the steps in creation order.
func newReconcilers(mgr mcmanager.Manager, cfg *config.ConnectionConfig, httpClient *http.Client) []reconciler {
	return []reconciler{
		&finalizerReconciler{},
		&validateReconciler{},
		&saTokenReconciler{mintTokenForServiceAccount: defaultSATokenMinter},
		&renewalCheckReconciler{canRequestOwnToken: defaultCanRequestOwnToken},
		&deliveryReconciler{
			httpClient:      httpClient,
			versions:        newVersionCache(),
			kcpExternalURL:  cfg.KcpExternalURL,
			kcpCABundlePath: cfg.KcpCABundlePath,
			apiReader:       apiReaderFromContext(mgr),
		},
	}
}

// reconcile runs the reconcilers in order, in reverse order on deletion, until one
// stops or fails.
func (c *Controller) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (ctrl.Result, error) {
	reconcilers := c.reconcilers
	if !conn.DeletionTimestamp.IsZero() {
		reconcilers = slices.Clone(reconcilers)
		slices.Reverse(reconcilers)
	}

	var requeueAfter time.Duration
	var err error
	for _, r := range reconcilers {
		var res result
		res, err = r.reconcile(ctx, cl, conn)
		requeueAfter = earliest(requeueAfter, res.requeueAfter)
		if err != nil || res.stop {
			break
		}
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, err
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

func setValid(conn *pmprovidersv1alpha1.Connection, status metav1.ConditionStatus, reason, msg string) {
	setCondition(conn, pmprovidersv1alpha1.ConnectionConditionValid, status, reason, msg)
}

func setKubeconfigDelivered(conn *pmprovidersv1alpha1.Connection, status metav1.ConditionStatus, reason, msg string) {
	setCondition(conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, status, reason, msg)
}

func setTokenRenewalAllowed(conn *pmprovidersv1alpha1.Connection, status metav1.ConditionStatus, reason, msg string) {
	setCondition(conn, pmprovidersv1alpha1.ConnectionConditionTokenRenewalAllowed, status, reason, msg)
}

func clearKubeconfigDelivered(conn *pmprovidersv1alpha1.Connection) {
	apimeta.RemoveStatusCondition(&conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
}

func setCondition(conn *pmprovidersv1alpha1.Connection, condType string, status metav1.ConditionStatus, reason, msg string) {
	apimeta.SetStatusCondition(&conn.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: conn.Generation,
	})
}
