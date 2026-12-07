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
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("controller", "TenantConnection").
		ChildLogger("name", req.Name).ChildLogger("namespace", req.Namespace)

	secret, err := r.findKubeconfigSecret(ctx, req.NamespacedName)
	if err != nil {
		return ctrl.Result{}, err
	}

	tenantConn := &remotev1alpha1.TenantConnection{}
	if err := r.Client.Get(ctx, req.NamespacedName, tenantConn); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("get TenantConnection: %w", err)
		}
		tenantConn = nil
	}

	if secret == nil {
		// PM deleted the Connection, or someone deleted the Secret: the
		// TenantConnection has nothing left to maintain.
		if tenantConn != nil && tenantConn.DeletionTimestamp == nil {
			log.Info().Msg("kubeconfig Secret is gone, deleting TenantConnection")
			if err := r.Client.Delete(ctx, tenantConn, ctrlruntimeclient.Preconditions{UID: &tenantConn.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return ctrl.Result{}, fmt.Errorf("delete TenantConnection: %w", err)
			}
		}
		return ctrl.Result{}, nil
	}
	if secret.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	if tenantConn == nil {
		if tenantConn, err = r.createTenantConnection(ctx, req.NamespacedName, secret); err != nil {
			return ctrl.Result{}, err
		}
		log.Info().Str("secret", secret.Name).Msg("created TenantConnection for kubeconfig Secret")
	}
	if tenantConn.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	kubeconfig, err := loadKubeconfig(secret)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("load kubeconfig from Secret %q: %w", secret.Name, err)
	}
	currentToken, err := currentTokenFromKubeconfig(kubeconfig)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read current token: %w", err)
	}
	saNamespace, saName, exp, err := parseSAToken(currentToken)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("parse current SA token: %w", err)
	}

	// If the token's exp is in the past, it is no longer renewable
	// against kcp. Mark the TenantConnection Revoked and wait: a fresh
	// delivery from PM rewrites the Secret, which brings us back here.
	//
	// TODO: garbage-collect TenantConnections that stay Revoked. PM
	// re-delivers live Connections every 30 minutes, so one that is
	// Revoked much longer than that will not come back (Connection
	// deleted and its best-effort DELETE lost, SA deleted, token rejected,
	// PM gone). Record since when it is Revoked (e.g. a Ready=False
	// condition's lastTransitionTime) and delete the kubeconfig Secret
	// after a configurable TTL; the TenantConnection follows. A later
	// delivery recreates both.
	if !exp.IsZero() && !time.Now().Before(exp) {
		if tenantConn.Status.Phase != remotev1alpha1.TenantConnectionPhaseRevoked {
			log.Info().Time("exp", exp).Msg("SA token expired, marking TenantConnection Revoked")
			tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseRevoked
			if err := r.Client.Status().Update(ctx, tenantConn); err != nil {
				return ctrl.Result{}, fmt.Errorf("mark TenantConnection Revoked: %w", err)
			}
		}
		return ctrl.Result{}, nil
	}

	if tenantConn.Status.Phase != remotev1alpha1.TenantConnectionPhaseActive {
		log.Info().Str("previousPhase", tenantConn.Status.Phase).Msg("SA token valid, marking TenantConnection Active")
		tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseActive
		if err := r.Client.Status().Update(ctx, tenantConn); err != nil {
			return ctrl.Result{}, fmt.Errorf("mark TenantConnection Active: %w", err)
		}
	}

	// If the token has a real exp and plenty of life remains, come back later.
	if !exp.IsZero() {
		threshold := time.Duration(float64(r.ttl()) * r.renewalThresholdFraction())
		if remaining := time.Until(exp); remaining > threshold {
			log.Debug().Time("exp", exp).Dur("remaining", remaining).Dur("requeueAfter", remaining-threshold).
				Msg("SA token still fresh, requeuing")
			return ctrl.Result{RequeueAfter: remaining - threshold}, nil
		}
	}

	if exp.IsZero() {
		log.Info().Str("sa", saNamespace+"/"+saName).Msg("SA token has no exp, renewing via TokenRequest")
	} else {
		log.Info().Str("sa", saNamespace+"/"+saName).Time("exp", exp).Msg("SA token near expiry, renewing")
	}

	newToken, newExp, err := r.mintSAToken(ctx, kubeconfig, saNamespace, saName)
	if err != nil {
		log.Error().Err(err).Str("sa", saNamespace+"/"+saName).Msg("TokenRequest failed")
		return ctrl.Result{}, fmt.Errorf("mint SA token: %w", err)
	}

	if err := r.writeKubeconfigWithToken(ctx, secret, kubeconfig, newToken); err != nil {
		return ctrl.Result{}, fmt.Errorf("write renewed kubeconfig Secret %q: %w", secret.Name, err)
	}

	now := metav1.Now()
	tenantConn.Status.LastRefreshed = &now
	if err := r.Client.Status().Update(ctx, tenantConn); err != nil {
		return ctrl.Result{}, fmt.Errorf("update TenantConnection.status for %q: %w", tenantConn.Name, err)
	}

	threshold := time.Duration(float64(r.ttl()) * r.renewalThresholdFraction())
	log.Info().Str("sa", saNamespace+"/"+saName).Time("newExp", newExp).Msg("SA token renewed")
	return ctrl.Result{RequeueAfter: time.Until(newExp) - threshold}, nil
}

// findKubeconfigSecret returns the kubeconfig Secret labelled for the
// TenantConnection key, or nil if there is none.
func (r *Reconciler) findKubeconfigSecret(ctx context.Context, key types.NamespacedName) (*corev1.Secret, error) {
	var list corev1.SecretList
	if err := r.Client.List(ctx, &list, ctrlruntimeclient.InNamespace(key.Namespace), ctrlruntimeclient.MatchingLabels{
		remotev1alpha1.KubeconfigLabelKey:       "true",
		remotev1alpha1.TenantConnectionLabelKey: key.Name,
	}); err != nil {
		return nil, fmt.Errorf("list kubeconfig Secrets: %w", err)
	}
	switch len(list.Items) {
	case 0:
		return nil, nil
	case 1:
		return &list.Items[0], nil
	default:
		return nil, reconcile.TerminalError(fmt.Errorf("%d kubeconfig Secrets labelled for TenantConnection %q, expected one", len(list.Items), key.Name))
	}
}

// createTenantConnection creates the TenantConnection for a kubeconfig
// Secret written by the remote providers agent server. Like the Secret,
// it is owned by the Tenant, so offboarding removes both.
func (r *Reconciler) createTenantConnection(ctx context.Context, key types.NamespacedName, secret *corev1.Secret) (*remotev1alpha1.TenantConnection, error) {
	tenantName := secret.Labels[remotev1alpha1.TenantLabelKey]
	owner := metav1.GetControllerOf(secret)
	if tenantName == "" || owner == nil || owner.Kind != "Tenant" || owner.Name != tenantName {
		return nil, reconcile.TerminalError(fmt.Errorf("kubeconfig Secret %q is not owned by the Tenant named in its %s label", secret.Name, remotev1alpha1.TenantLabelKey))
	}
	tenantConn := &remotev1alpha1.TenantConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:      key.Name,
			Namespace: key.Namespace,
			Labels:    map[string]string{remotev1alpha1.TenantLabelKey: tenantName},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: owner.APIVersion,
				Kind:       owner.Kind,
				Name:       owner.Name,
				UID:        owner.UID,
			}},
		},
		Spec: remotev1alpha1.TenantConnectionSpec{
			TenantRef:           corev1.LocalObjectReference{Name: tenantName},
			KubeconfigSecretRef: &corev1.LocalObjectReference{Name: secret.Name},
		},
	}
	if err := r.Client.Create(ctx, tenantConn); err != nil {
		return nil, fmt.Errorf("create TenantConnection: %w", err)
	}
	return tenantConn, nil
}

// mintSAToken calls kcp's TokenRequest subresource for the given SA,
// using the current kubeconfig for authentication. Returns the new
// bearer token and its server-provided expiration timestamp.
func (r *Reconciler) mintSAToken(ctx context.Context, kubeconfig *clientcmdapi.Config, saNamespace, saName string) (string, time.Time, error) {
	restCfg, err := clientcmd.NewDefaultClientConfig(*kubeconfig, nil).ClientConfig()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("build REST config: %w", err)
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("build clientset: %w", err)
	}
	ttl := int64(r.ttl().Seconds())
	tr, err := clientset.CoreV1().ServiceAccounts(saNamespace).CreateToken(ctx, saName,
		&authv1.TokenRequest{Spec: authv1.TokenRequestSpec{ExpirationSeconds: &ttl}},
		metav1.CreateOptions{},
	)
	if err != nil {
		return "", time.Time{}, err
	}
	if tr.Status.Token == "" {
		return "", time.Time{}, fmt.Errorf("TokenRequest for %s/%s returned empty token", saNamespace, saName)
	}
	return tr.Status.Token, tr.Status.ExpirationTimestamp.Time, nil
}

// writeKubeconfigWithToken rewrites the kubeconfig in `secret` with
// `newToken` in every AuthInfo, then updates the Secret.
func (r *Reconciler) writeKubeconfigWithToken(ctx context.Context, secret *corev1.Secret, kubeconfig *clientcmdapi.Config, newToken string) error {
	for name, auth := range kubeconfig.AuthInfos {
		if auth == nil {
			continue
		}
		auth.Token = newToken
		kubeconfig.AuthInfos[name] = auth
	}
	bytes, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		return fmt.Errorf("serialize kubeconfig: %w", err)
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data[kubeconfigSecretKey(secret)] = bytes
	return r.Client.Update(ctx, secret)
}

// kubeconfigSecretKey picks the data key the handshake wrote under.
// The handler writes "kubeconfig" today; this falls back to it if the
// Secret has no kubeconfig-looking key.
func kubeconfigSecretKey(secret *corev1.Secret) string {
	const defaultKey = "kubeconfig"
	if _, ok := secret.Data[defaultKey]; ok {
		return defaultKey
	}
	// Pick the first key that parses as a kubeconfig.
	for k, v := range secret.Data {
		if _, err := clientcmd.Load(v); err == nil {
			return k
		}
	}
	return defaultKey
}

func loadKubeconfig(secret *corev1.Secret) (*clientcmdapi.Config, error) {
	raw, ok := secret.Data[kubeconfigSecretKey(secret)]
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("Secret has no kubeconfig data")
	}
	return clientcmd.Load(raw)
}

// currentTokenFromKubeconfig returns the bearer token from the
// kubeconfig's current-context AuthInfo. Returns an error if no token
// is present.
func currentTokenFromKubeconfig(kubeconfig *clientcmdapi.Config) (string, error) {
	ctxName := kubeconfig.CurrentContext
	kctx, ok := kubeconfig.Contexts[ctxName]
	if !ok || kctx == nil {
		return "", fmt.Errorf("current-context %q not found", ctxName)
	}
	auth, ok := kubeconfig.AuthInfos[kctx.AuthInfo]
	if !ok || auth == nil {
		return "", fmt.Errorf("authinfo %q not found", kctx.AuthInfo)
	}
	if auth.Token == "" {
		return "", fmt.Errorf("authinfo %q has no token", kctx.AuthInfo)
	}
	return auth.Token, nil
}

// parseSAToken extracts the ServiceAccount namespace, name, and
// expiry from a Kubernetes-issued JWT. Works for both projected tokens
// (modern "kubernetes.io" claims) and legacy static tokens, by reading
// the "sub" claim which is "system:serviceaccount:NS:NAME" in both.
// The exp value is the zero Time if the claim is absent (legacy
// tokens, for example).
func parseSAToken(token string) (namespace, name string, exp time.Time, err error) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return "", "", time.Time{}, fmt.Errorf("token is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", time.Time{}, fmt.Errorf("decode claims: %w", err)
	}
	var claims struct {
		Sub string `json:"sub"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", "", time.Time{}, fmt.Errorf("parse claims: %w", err)
	}
	const prefix = "system:serviceaccount:"
	if !strings.HasPrefix(claims.Sub, prefix) {
		return "", "", time.Time{}, fmt.Errorf("sub %q is not a ServiceAccount", claims.Sub)
	}
	rest := strings.TrimPrefix(claims.Sub, prefix)
	nsName := strings.SplitN(rest, ":", 2)
	if len(nsName) != 2 || nsName[0] == "" || nsName[1] == "" {
		return "", "", time.Time{}, fmt.Errorf("sub %q does not encode ns:name", claims.Sub)
	}
	if claims.Exp != 0 {
		exp = time.Unix(claims.Exp, 0)
	}
	return nsName[0], nsName[1], exp, nil
}
