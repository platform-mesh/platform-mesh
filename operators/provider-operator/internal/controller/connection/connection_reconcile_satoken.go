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
	"fmt"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// saTokenReconciler ensures the Connection's SA-token Secret exists and has a
// token. A missing ServiceAccount sets KubeconfigDelivered=False/
// ServiceAccountNotFound; a Secret without a token yet sets
// KubeconfigDelivered=False/SATokenPending. Both stop the sequence.
//
// On deletion it does nothing: the Secret is owned by the Connection and
// garbage-collected with it.
type saTokenReconciler struct {
	mintTokenForServiceAccount func(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (string, error)
}

func (r *saTokenReconciler) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (result, error) {
	if !conn.DeletionTimestamp.IsZero() {
		return result{}, nil
	}

	// kcp deletes a token Secret whose ServiceAccount does not exist, so
	// without this check the Connection would recreate it on every requeue.
	saName := conn.Spec.ServiceAccountRef.Name
	if err := cl.Get(ctx, types.NamespacedName{Name: saName, Namespace: conn.Namespace}, &corev1.ServiceAccount{}); err != nil {
		if apierrors.IsNotFound(err) {
			setKubeconfigDelivered(conn, metav1.ConditionFalse,
				pmprovidersv1alpha1.ConnectionServiceAccountNotFoundReason,
				fmt.Sprintf("ServiceAccount %s/%s not found", conn.Namespace, saName))
			return result{stop: true, requeueAfter: retryRejected}, nil
		}
		return result{}, fmt.Errorf("get ServiceAccount %s/%s: %w", conn.Namespace, saName, err)
	}

	token, err := r.mintTokenForServiceAccount(ctx, cl, conn)
	if err != nil {
		return result{}, fmt.Errorf("mint SA token for %s/%s: %w", conn.Namespace, saName, err)
	}
	if token == "" {
		setKubeconfigDelivered(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionSATokenPendingReason,
			"waiting for the ServiceAccount token")
		return result{stop: true, requeueAfter: retrySATokenEmpty}, nil
	}
	return result{}, nil
}

func saTokenSecretName(conn *pmprovidersv1alpha1.Connection) string {
	return "connection-" + string(conn.UID) + "-token"
}

// serviceAccountToken returns the token in the Connection's SA-token Secret, or
// "" if there is none yet.
func serviceAccountToken(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (string, error) {
	secret := &corev1.Secret{}
	if err := cl.Get(ctx, types.NamespacedName{Name: saTokenSecretName(conn), Namespace: conn.Namespace}, secret); err != nil {
		return "", ctrlruntimeclient.IgnoreNotFound(err)
	}
	return string(secret.Data[corev1.ServiceAccountTokenKey]), nil
}

// defaultSATokenMinter ensures a kubernetes.io/service-account-token
// Secret exists for the Connection's ServiceAccount and returns its
// populated token. If the token field is not yet populated by the k8s
// SA-token controller it returns ("", nil) so the caller can requeue
// instead of blocking.
//
// TokenRequest would be cleaner but requires kcp to support
// subresource PermissionClaims. Until a tagged kcp release ships that,
// long-lived SA-token Secrets are the only path.
//
// TODO: switch to TokenRequest once kcp supports subresource
// PermissionClaims. The token minted here has no exp, which has two
// costs until then:
//   - the remote side holds a credential that never expires, however
//     often the remote providers agent renews it;
//   - every resync (resyncInterval) overwrites the agent's renewed
//     token with this one, and the agent, seeing no exp, immediately
//     renews again: two Secret writes and a TokenRequest per Connection
//     per resync.
//
// With TokenRequest, mint a short-lived token per delivery.
func defaultSATokenMinter(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (string, error) {
	name := saTokenSecretName(conn)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: conn.Namespace,
			Annotations: map[string]string{
				corev1.ServiceAccountNameKey: conn.Spec.ServiceAccountRef.Name,
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: pmprovidersv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Connection",
				Name:       conn.Name,
				UID:        conn.UID,
			}},
		},
		Type: corev1.SecretTypeServiceAccountToken,
	}
	err := cl.Create(ctx, sec)
	switch {
	case err == nil:
		// A Secret created just now has no token yet.
		return "", nil
	case !apierrors.IsAlreadyExists(err):
		return "", fmt.Errorf("create SA-token Secret %s/%s: %w", conn.Namespace, name, err)
	}
	return serviceAccountToken(ctx, cl, conn)
}
