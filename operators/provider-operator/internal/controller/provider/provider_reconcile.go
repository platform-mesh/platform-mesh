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

package provider

import (
	"context"
	"slices"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	mcclient "github.com/kcp-dev/multicluster-provider/client"
)

// pollInterval is how often the controller checks on things it cannot watch, such as
// the provider workspace in root:providers.
const pollInterval = 5 * time.Second

// result tells the reconciler sequence whether to go on, and when to reconcile again.
type result struct {
	// stop skips the remaining reconcilers, e.g. while waiting for the workspace.
	stop bool
	// requeueAfter asks for another reconciliation after this long; zero asks for none.
	requeueAfter time.Duration
}

// reconciler is one step of the Provider reconciliation. It changes provider in
// memory; Reconcile writes the changes back. A step that changes finalizers must
// stop the sequence, so that they are persisted before anything else is created.
// Every step handles deletion itself: on deletion the steps run in reverse order.
//
// cl is a client scoped to the engaged cluster (the one that has the APIBinding).
type reconciler interface {
	reconcile(ctx context.Context, cl ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (result, error)
}

// newReconcilers returns the steps in creation order.
func newReconcilers(kcpAdminClient mcclient.ClusterClient, opts Options, mint tokenMinter, now func() time.Time) []reconciler {
	return []reconciler{
		&finalizerReconciler{},
		&workspaceReconciler{
			kcpAdminClient:  kcpAdminClient,
			providersWsPath: opts.ProvidersWorkspace,
		},
		&serviceAccountReconciler{
			kcpAdminClient:  kcpAdminClient,
			providersWsPath: opts.ProvidersWorkspace,
		},
		&kubeconfigReconciler{
			kcpAdminClient:  kcpAdminClient,
			providersWsPath: opts.ProvidersWorkspace,
			frontProxyURL:   opts.FrontProxyURL,
			tokenExpiration: opts.TokenExpiration,
			mintToken:       mint,
			now:             now,
		},
	}
}

// reconcile runs the reconcilers in order, in reverse order on deletion, until one
// stops or fails. The Ready condition is updated afterwards in any case.
func (c *Controller) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (ctrl.Result, error) {
	reconcilers := c.reconcilers
	if !provider.DeletionTimestamp.IsZero() {
		reconcilers = slices.Clone(reconcilers)
		slices.Reverse(reconcilers)
	}

	var requeueAfter time.Duration
	var err error
	for _, r := range reconcilers {
		var res result
		res, err = r.reconcile(ctx, cl, provider)
		requeueAfter = earliest(requeueAfter, res.requeueAfter)
		if err != nil || res.stop {
			break
		}
	}

	updateReadyCondition(provider)

	return ctrl.Result{RequeueAfter: requeueAfter}, err
}

// earliest returns the shorter of two requeue delays.
// Because zero means "don't requeue", min(a,b) would return wrong result.
// That's why in those cases the other value is returned.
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

func setCondition(provider *pmprovidersv1alpha1.Provider, condType string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&provider.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: provider.Generation,
	})
}
