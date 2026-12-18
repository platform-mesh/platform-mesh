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
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// finalizerReconciler adds the finalizer.
//
// It runs first on creation and last on deletion, where it removes the
// finalizer once the delivery step has asked the server to remove the
// kubeconfig.
type finalizerReconciler struct{}

func (r *finalizerReconciler) reconcile(_ context.Context, _ ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (result, error) {
	if !conn.DeletionTimestamp.IsZero() {
		controllerutil.RemoveFinalizer(conn, finalizer)
		return result{}, nil
	}
	// Persist the finalizer before anything is delivered. Adding it does not
	// change the generation, so it triggers no reconciliation (see
	// SetupWithManager): come back right away.
	if controllerutil.AddFinalizer(conn, finalizer) {
		return result{stop: true, requeueAfter: time.Second}, nil
	}
	return result{}, nil
}
