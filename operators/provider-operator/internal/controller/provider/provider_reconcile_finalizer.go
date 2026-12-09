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

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// finalizerReconciler adds the finalizer.
//
// It also replaces the legacy ones of platform-mesh-operator.
//
// It runs first on creation and last on deletion, where it
// removes all of them once the other reconcilers have cleaned up.
type finalizerReconciler struct{}

func (r *finalizerReconciler) reconcile(_ context.Context, _ ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (result, error) {
	changed := false
	for _, f := range legacyFinalizers {
		changed = controllerutil.RemoveFinalizer(provider, f) || changed
	}

	if !provider.DeletionTimestamp.IsZero() {
		controllerutil.RemoveFinalizer(provider, finalizer)
		return result{}, nil
	}

	changed = controllerutil.AddFinalizer(provider, finalizer) || changed
	// Persist the finalizer before the workspace is created. The patch triggers the
	// next reconciliation.
	return result{stop: changed}, nil
}
