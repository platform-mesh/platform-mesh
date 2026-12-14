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
	"net/url"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// validateReconciler checks the Connection's url and registration token, and
// sets the Valid condition. It stops the sequence while either is unusable.
//
// On deletion it does nothing.
type validateReconciler struct{}

func (r *validateReconciler) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (result, error) {
	if !conn.DeletionTimestamp.IsZero() {
		return result{}, nil
	}

	_, reason, message, err := registrationToken(ctx, cl, conn)
	switch {
	case err != nil:
		return result{}, err
	case reason != "":
		setValid(conn, metav1.ConditionFalse, reason, message)
		clearKubeconfigDelivered(conn)
		// A changed url triggers a reconciliation; a Secret that appears or
		// changes does not.
		if reason == pmprovidersv1alpha1.ConnectionInvalidURLReason {
			return result{stop: true}, nil
		}
		return result{stop: true, requeueAfter: retryRejected}, nil
	}

	setValid(conn, metav1.ConditionTrue, pmprovidersv1alpha1.ConnectionValidReason, "Connection is valid")
	return result{}, nil
}

// registrationToken returns the Connection's registration token. When the url
// or the token is unusable, it returns the Valid condition's reason and a
// message that says why instead.
func registrationToken(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (token agentclient.Token, reason, message string, err error) {
	// The CRD requires https as well. The check here does not depend on the
	// CRD: the SA token must never be sent in plain text.
	if !isHTTPSURL(conn.Spec.URL) {
		return agentclient.Token{}, pmprovidersv1alpha1.ConnectionInvalidURLReason,
			fmt.Sprintf("url %q is not an https URL", conn.Spec.URL), nil
	}

	ref := conn.Spec.RegistrationTokenSecretRef
	key := ref.Key
	if key == "" {
		key = "registrationToken"
	}
	tokenSecret := &corev1.Secret{}
	if err := cl.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: conn.Namespace}, tokenSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return agentclient.Token{}, pmprovidersv1alpha1.ConnectionRegistrationTokenSecretMissingReason,
				fmt.Sprintf("Secret %s/%s not found", conn.Namespace, ref.Name), nil
		}
		return agentclient.Token{}, "", "", fmt.Errorf("get registration-token Secret %s/%s: %w", conn.Namespace, ref.Name, err)
	}
	rawToken := tokenSecret.Data[key]
	if len(rawToken) == 0 {
		return agentclient.Token{}, pmprovidersv1alpha1.ConnectionRegistrationTokenSecretMissingReason,
			fmt.Sprintf("Secret %s/%s has no value at key %q", conn.Namespace, ref.Name, key), nil
	}

	token, err = agentclient.ParseToken(string(rawToken))
	if err != nil {
		return agentclient.Token{}, pmprovidersv1alpha1.ConnectionInvalidRegistrationTokenReason,
			fmt.Sprintf("registration token did not parse: %v", err), nil
	}
	return token, "", "", nil
}

func isHTTPSURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != ""
}
