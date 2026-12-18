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
	"fmt"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	corev1 "k8s.io/api/core/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// secretReconciler ties the TenantConnection's lifetime to its kubeconfig
// Secret. When the Secret is gone (Platform Mesh deleted the Connection, or
// someone deleted the Secret), it deletes the TenantConnection. When the
// TenantConnection is deleted, it deletes the Secret; the next delivery
// writes it again, unless the provider has rotated the Tenant's
// registration token.
type secretReconciler struct {
	client ctrlruntimeclient.Client
}

func (r *secretReconciler) reconcile(ctx context.Context, tenantConn *remotev1alpha1.TenantConnection, secret *corev1.Secret) (result, error) {
	log := logger.LoadLoggerFromContext(ctx)

	if !tenantConn.DeletionTimestamp.IsZero() {
		if secret == nil {
			return result{}, nil
		}
		log.Info().Str("secret", secret.Name).Msg("TenantConnection is being deleted, deleting kubeconfig Secret")
		if err := r.client.Delete(ctx, secret, ctrlruntimeclient.Preconditions{UID: &secret.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return result{}, fmt.Errorf("delete kubeconfig Secret %q: %w", secret.Name, err)
		}
		return result{}, nil
	}

	if secret == nil {
		log.Info().Msg("kubeconfig Secret is gone, deleting TenantConnection")
		if err := r.client.Delete(ctx, tenantConn, ctrlruntimeclient.Preconditions{UID: &tenantConn.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return result{}, fmt.Errorf("delete TenantConnection: %w", err)
		}
		return result{stop: true}, nil
	}
	return result{stop: !secret.DeletionTimestamp.IsZero()}, nil
}
