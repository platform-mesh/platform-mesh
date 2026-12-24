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
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"strings"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// tokenReconciler creates the Tenant's registration token Secret if it is
// missing, and sets status.tokenID and Ready from it.
//
// On deletion it does nothing: the Secret is owned by the Tenant and
// garbage-collected with it.
type tokenReconciler struct {
	client    ctrlruntimeclient.Client
	scheme    *runtime.Scheme
	namespace string
}

func (r *tokenReconciler) reconcile(ctx context.Context, tenant *remotev1alpha1.Tenant) (result, error) {
	if !tenant.DeletionTimestamp.IsZero() {
		return result{}, nil
	}
	log := logger.LoadLoggerFromContext(ctx)

	secretName := remotev1alpha1.RegistrationTokenSecretName(tenant.Name)
	tenant.Status.RegistrationTokenSecretRef = &corev1.SecretReference{Name: secretName, Namespace: r.namespace}
	secret := &corev1.Secret{}
	err := r.client.Get(ctx, types.NamespacedName{Name: secretName, Namespace: r.namespace}, secret)

	switch {
	case apierrors.IsNotFound(err):
		// Either this is a new Tenant so it doesn't have the registration token Secret yet,
		// or the Secret was deleted (e.g. the user wants to rotate it). We mint a new one.
		log.Info().Str("secret", secretName).Msg("Secret missing, minting registration token")
		tokenID, err := r.mint(ctx, tenant, secretName)
		if err != nil {
			log.Error().Err(err).Str("secret", secretName).Msg("mint failed")
			return result{}, err
		}
		tenant.Status.TokenID = tokenID
		setTenantReady(tenant, metav1.ConditionTrue, remotev1alpha1.TenantReadyReason,
			"registration token is ready")
		log.Info().Str("tokenID", tokenID).Msg("registration token minted")
		return result{}, nil

	case err != nil:
		return result{}, fmt.Errorf("get Secret %q: %w", secretName, err)
	}

	if owner := metav1.GetControllerOf(secret); owner == nil {
		// Orphaned, e.g. by `kubectl delete tenant --cascade=orphan`: adopt it.
		if err := controllerutil.SetControllerReference(tenant, secret, r.scheme); err != nil {
			return result{}, fmt.Errorf("set owner reference on Secret %q: %w", secretName, err)
		}
		if err := r.client.Update(ctx, secret); err != nil {
			return result{}, fmt.Errorf("adopt Secret %q: %w", secretName, err)
		}
		log.Info().Str("secret", secretName).Msg("adopted orphaned Secret")
	} else if owner.UID != tenant.UID {
		// Left over from a deleted Tenant of the same name. The garbage
		// collector deletes it, which reconciles this Tenant again.
		msg := fmt.Sprintf("Secret %s is left over from a deleted Tenant, waiting for it to be deleted", secretName)
		log.Info().Str("secret", secretName).Msg(msg)
		setTenantReady(tenant, metav1.ConditionFalse, remotev1alpha1.TenantNotReadyAwaitingSecretReason, msg)
		return result{}, nil
	}

	tokenID, err := tokenIDFromSecret(secret)
	if err != nil {
		log.Info().Err(err).Str("secret", secretName).Msg("Secret present but not usable")
		setTenantReady(tenant, metav1.ConditionFalse, remotev1alpha1.TenantNotReadyAwaitingSecretReason, err.Error())
		return result{}, nil
	}
	if tenant.Status.TokenID != tokenID {
		log.Info().Str("tokenID", tokenID).Msg("status.tokenID reconciled from Secret")
	}
	tenant.Status.TokenID = tokenID
	setTenantReady(tenant, metav1.ConditionTrue, remotev1alpha1.TenantReadyReason,
		"registration token is ready")
	return result{}, nil
}

// tokenIDFromSecret returns the tokenID of the registration token in the
// Secret. The server finds the Secret by its TokenIDLabelKey label and
// verifies with the token in its data, so both must be there and agree.
func tokenIDFromSecret(secret *corev1.Secret) (string, error) {
	labelID := secret.Labels[remotev1alpha1.TokenIDLabelKey]
	if labelID == "" {
		return "", fmt.Errorf("label %s is missing", remotev1alpha1.TokenIDLabelKey)
	}
	rawToken := secret.Data[remotev1alpha1.RegistrationTokenSecretKey]
	if len(rawToken) == 0 {
		return "", fmt.Errorf("registration token is missing")
	}
	parsedToken, err := agentclient.ParseToken(string(rawToken))
	if err != nil {
		return "", fmt.Errorf("registration token did not parse: %w", err)
	}
	if parsedToken.TokenID != labelID {
		return "", fmt.Errorf("label %s is %q, but the registration token's ID is %q", remotev1alpha1.TokenIDLabelKey, labelID, parsedToken.TokenID)
	}
	return labelID, nil
}

// mint creates the registration token Secret with a new token and returns its
// tokenID.
func (r *tokenReconciler) mint(ctx context.Context, tenant *remotev1alpha1.Tenant, secretName string) (string, error) {
	tokenID, err := newTokenID()
	if err != nil {
		return "", fmt.Errorf("generate tokenID: %w", err)
	}
	hmacSecret, err := newHMACSecret()
	if err != nil {
		return "", fmt.Errorf("generate HMAC secret: %w", err)
	}

	registrationToken := agentclient.Token{
		TokenID: tokenID,
		Secret:  hmacSecret,
	}.String()

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: r.namespace,
			Labels:    map[string]string{remotev1alpha1.TokenIDLabelKey: tokenID},
		},
		Data: map[string][]byte{remotev1alpha1.RegistrationTokenSecretKey: []byte(registrationToken)},
	}
	if err := controllerutil.SetControllerReference(tenant, secret, r.scheme); err != nil {
		return "", fmt.Errorf("set owner reference on Secret %q: %w", secretName, err)
	}
	if err := r.client.Create(ctx, secret); err != nil {
		return "", fmt.Errorf("create Secret %q: %w", secretName, err)
	}

	return tokenID, nil
}

func setTenantReady(tenant *remotev1alpha1.Tenant, status metav1.ConditionStatus, reason, msg string) {
	apimeta.SetStatusCondition(&tenant.Status.Conditions, metav1.Condition{
		Type:               remotev1alpha1.TenantReady,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: tenant.Generation,
	})
}

// newTokenID returns a random tokenID. Not sensitive.
func newTokenID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf[:])), nil
}

// newHMACSecret returns a random 32-byte HMAC key, the secret part of the
// token.
func newHMACSecret() ([]byte, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}
