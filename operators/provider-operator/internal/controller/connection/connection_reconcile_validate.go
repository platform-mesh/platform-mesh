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
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// validateReconciler reads the registration-token Secret referenced by
// the Connection and parses the pmrt1 registration token.
type validateReconciler struct{}

// reconcile validates the Connection by parsing the referenced registration token.
// If valid, it sets ConnectionConditionValid=True, and also returns that parsed token.
func (*validateReconciler) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (agentclient.Token, ctrl.Result, bool, error) {
	ref := conn.Spec.RegistrationTokenSecretRef
	key := ref.Key
	if key == "" {
		key = "registrationToken"
	}
	tokenSecret := &corev1.Secret{}
	if err := cl.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: conn.Namespace}, tokenSecret); err != nil {
		if apierrors.IsNotFound(err) {
			setValid(conn, metav1.ConditionFalse,
				pmprovidersv1alpha1.ConnectionRegistrationTokenSecretMissingReason,
				fmt.Sprintf("Secret %s/%s not found", conn.Namespace, ref.Name))
			clearKubeconfigDelivered(conn)
			return agentclient.Token{}, ctrl.Result{RequeueAfter: retryRejected}, true, nil
		}
		return agentclient.Token{}, ctrl.Result{}, true, fmt.Errorf("get registration-token Secret %s/%s: %w", conn.Namespace, ref.Name, err)
	}
	rawToken, ok := tokenSecret.Data[key]
	if !ok || len(rawToken) == 0 {
		setValid(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionRegistrationTokenSecretMissingReason,
			fmt.Sprintf("Secret %s/%s has no value at key %q", conn.Namespace, ref.Name, key))
		clearKubeconfigDelivered(conn)
		return agentclient.Token{}, ctrl.Result{RequeueAfter: retryRejected}, true, nil
	}

	parsed, err := agentclient.ParseToken(string(rawToken))
	if err != nil {
		setValid(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionInvalidRegistrationTokenReason,
			fmt.Sprintf("registration token did not parse: %v", err))
		clearKubeconfigDelivered(conn)
		return agentclient.Token{}, ctrl.Result{RequeueAfter: retryRejected}, true, nil
	}

	setValid(conn, metav1.ConditionTrue,
		pmprovidersv1alpha1.ConnectionValidReason,
		"Connection is valid")
	return parsed, ctrl.Result{}, false, nil
}
