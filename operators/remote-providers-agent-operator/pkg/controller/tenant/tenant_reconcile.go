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

package tenant

import (
	"context"
	"slices"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
)

// result tells the reconciler sequence whether to go on.
type result struct {
	// stop skips the remaining reconcilers.
	stop bool
}

// reconciler is one step of the Tenant reconciliation. It changes tenant in
// memory; Reconcile writes the status back. Every step handles deletion
// itself: on deletion the steps run in reverse order.
type reconciler interface {
	reconcile(ctx context.Context, tenant *remotev1alpha1.Tenant) (result, error)
}

// reconcilers returns the steps in creation order.
func (r *Reconciler) reconcilers() []reconciler {
	return []reconciler{
		&tokenReconciler{client: r.Client, scheme: r.Scheme, namespace: r.Namespace},
	}
}

// reconcile runs the reconcilers in order, in reverse order on deletion, until one
// stops or fails.
func (r *Reconciler) reconcile(ctx context.Context, tenant *remotev1alpha1.Tenant) error {
	reconcilers := r.reconcilers()
	if !tenant.DeletionTimestamp.IsZero() {
		slices.Reverse(reconcilers)
	}

	for _, step := range reconcilers {
		res, err := step.reconcile(ctx, tenant)
		if err != nil {
			return err
		}
		if res.stop {
			break
		}
	}
	return nil
}
