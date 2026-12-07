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
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

func registrationTokenSecretName(tenant *remotev1alpha1.Tenant) string {
	return tenant.Name + "-registration-token"
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("controller", "Tenant").
		ChildLogger("name", req.Name).ChildLogger("namespace", req.Namespace)

	tenant := &remotev1alpha1.Tenant{}
	if err := r.Client.Get(ctx, req.NamespacedName, tenant); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}

	secretName := registrationTokenSecretName(tenant)
	secret := &corev1.Secret{}
	err := r.Client.Get(ctx, types.NamespacedName{Name: secretName, Namespace: tenant.Namespace}, secret)

	switch {
	case apierrors.IsNotFound(err):
		// Secret is missing: either this is a new Tenant or it was deleted
		// (i.e. user wants rotation). We create it now.
		log.Info().Str("secret", secretName).Msg("Secret missing, minting registration token")
		tokenID, err := r.mint(ctx, tenant, secretName)
		if err != nil {
			log.Error().Err(err).Str("secret", secretName).Msg("mint failed")
			return ctrl.Result{}, err
		}
		tenant.Status.TokenID = tokenID
		setTenantReady(tenant, metav1.ConditionTrue, remotev1alpha1.TenantReadyReason,
			"registration token is ready")
		log.Info().Str("tokenID", tokenID).Msg("registration token minted")
		return ctrl.Result{}, r.Client.Status().Update(ctx, tenant)

	case err != nil:
		return ctrl.Result{}, fmt.Errorf("get Secret %q: %w", secretName, err)
	}

	// Secret exists. Ensure status.TokenID matches the ID on the Secret.
	tokenID, err := tokenIDFromSecret(secret)
	if err != nil {
		log.Info().Err(err).Str("secret", secretName).Msg("Secret present but not usable")
		setTenantReady(tenant, metav1.ConditionFalse, remotev1alpha1.TenantNotReadyAwaitingSecretReason, err.Error())
		return ctrl.Result{}, r.Client.Status().Update(ctx, tenant)
	}
	if tenant.Status.TokenID != tokenID {
		log.Info().Str("tokenID", tokenID).Msg("status.tokenID reconciled from Secret")
		tenant.Status.TokenID = tokenID
		setTenantReady(tenant, metav1.ConditionTrue, remotev1alpha1.TenantReadyReason,
			"registration token is ready")
		return ctrl.Result{}, r.Client.Status().Update(ctx, tenant)
	}

	return ctrl.Result{}, nil
}

// tokenIDFromSecret returns the tokenID carried by the Secret,
// preferring the TokenIDLabelKey label (authoritative, set atomically
// by mint) and falling back to parsing the registration-token data for
// Secrets written before the label was introduced.
func tokenIDFromSecret(secret *corev1.Secret) (string, error) {
	if id, ok := secret.Labels[remotev1alpha1.TokenIDLabelKey]; ok && id != "" {
		return id, nil
	}
	rawToken, ok := secret.Data[remotev1alpha1.RegistrationTokenSecretKey]
	if !ok || len(rawToken) == 0 {
		return "", fmt.Errorf("registration token is missing")
	}
	parsedToken, err := agentclient.ParseToken(string(rawToken))
	if err != nil {
		return "", fmt.Errorf("registration token did not parse: %w", err)
	}
	return parsedToken.TokenID, nil
}

// mint generates a fresh (tokenID, hmacSecret) and writes it to Secret using Create.
// Returns tokenID on success.
func (r *Reconciler) mint(ctx context.Context, tenant *remotev1alpha1.Tenant, secretName string) (string, error) {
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
			Namespace: tenant.Namespace,
			Labels:    map[string]string{remotev1alpha1.TokenIDLabelKey: tokenID},
		},
		Data: map[string][]byte{remotev1alpha1.RegistrationTokenSecretKey: []byte(registrationToken)},
	}
	if err := controllerutil.SetControllerReference(tenant, secret, r.Scheme); err != nil {
		return "", fmt.Errorf("set owner reference on Secret %q: %w", secretName, err)
	}
	if err := r.Client.Create(ctx, secret); err != nil {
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

// newHMACSecret returns 32 random bytes for use
// as the HMAC key in the per-/connect call credential.
// This is the sensitive part of the token.
func newHMACSecret() ([]byte, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}
