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

// Package tenant holds the Tenant controller.
package tenant

import (
	"context"
	"errors"
	"fmt"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Reconciler creates each Tenant's registration token Secret. Deleting the
// Secret rotates the token: the next reconcile creates a new one, and
// requests with the old token are refused.
type Reconciler struct {
	Client ctrlruntimeclient.Client
	Scheme *runtime.Scheme

	// Namespace holds the registration token Secrets.
	Namespace string
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("tenant").
		For(&remotev1alpha1.Tenant{}).
		Owns(&corev1.Secret{}).
		Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("controller", "tenant").
		ChildLogger("name", req.Name)
	ctx = logger.SetLoggerInContext(ctx, log)

	tenant := &remotev1alpha1.Tenant{}
	if err := r.Client.Get(ctx, req.NamespacedName, tenant); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	old := tenant.DeepCopy()

	reconcileErr := r.reconcile(ctx, tenant)

	if err := commit(ctx, r.Client, old, tenant); err != nil {
		return ctrl.Result{}, errors.Join(reconcileErr, err)
	}
	return ctrl.Result{}, reconcileErr
}

// commit patches the status of tenant if it differs from old.
func commit(ctx context.Context, cl ctrlruntimeclient.Client, old, tenant *remotev1alpha1.Tenant) error {
	if equality.Semantic.DeepEqual(old.Status, tenant.Status) {
		return nil
	}
	base := tenant.DeepCopy()
	base.Status = old.Status
	if err := cl.Status().Patch(ctx, tenant.DeepCopy(), ctrlruntimeclient.MergeFrom(base)); ctrlruntimeclient.IgnoreNotFound(err) != nil {
		return fmt.Errorf("patch Tenant status: %w", err)
	}
	return nil
}
