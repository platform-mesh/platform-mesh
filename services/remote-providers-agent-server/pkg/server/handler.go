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

// Package server implements the remote providers agent's /connect HTTP
// handlers.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const kubeconfigSecretKey = "kubeconfig"

// KubeconfigLabelKey is the label key applied on every kubeconfig Secret we write.
// Clients can filter by this. Value is set to just "true" - not used.
const KubeconfigLabelKey = "remote.providers.platform-mesh.io/kubeconfig"

// TenantLabelKey is the label key we write on every TenantConnection.
// Its value is the name of this TenantConnection's parent Tenant.
const TenantLabelKey = "remote.providers.platform-mesh.io/tenant"

// maxRequestBodyBytes caps the handshake request body.
//
// The actual payload carries only the URL, a PEM CA bundle, and a k8s SA token.
const maxRequestBodyBytes = 64 << 10

// Handler serves POST /v1/connect on the remote provider's cluster. The
// caller (PM's provider-operator) presents a Bearer JWT signed with the
// HMAC key of some Tenant on this cluster, plus a body containing the
// kubeconfig to deliver. On a verified handshake the Handler creates or
// updates the TenantConnection for the body's connectionID and writes the
// kubeconfig into a Secret owned by that TenantConnection, then responds
// 200 with an empty body. Retries and re-handshakes for the same
// connectionID land on the same TenantConnection.
//
// This type is a plain http.Handler. TLS termination, listen address,
// timeouts, and connection caps live in cmd.
type Handler struct {
	Client      client.Client
	Scheme      *runtime.Scheme
	ReplayCache *agentclient.ReplayCache
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		http.Error(w, "read body", http.StatusBadRequest)
		return
	}
	jwt, err := parseBearer(r.Header.Get("Authorization"))
	if err != nil {
		writeError(w, logFromRequest(r), err)
		return
	}
	handshake, err := h.doHandshake(r.Context(), jwt, body)
	if err != nil {
		writeError(w, logFromRequest(r), err)
		return
	}
	if err := h.doCommit(r.Context(), handshake); err != nil {
		writeError(w, logFromRequest(r), err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

type validatedHandshake struct {
	tenant  *remotev1alpha1.Tenant
	payload *agentclientv1.HandshakeRequest
}

func (h *Handler) doHandshake(ctx context.Context, jwt string, body []byte) (*validatedHandshake, error) {
	tenant, err := h.verifyCredential(ctx, jwt, body)
	if err != nil {
		return nil, err
	}
	payload, err := decodePayload(body)
	if err != nil {
		return nil, err
	}
	return &validatedHandshake{tenant: tenant, payload: payload}, nil
}

func (h *Handler) verifyCredential(ctx context.Context, jwt string, body []byte) (*remotev1alpha1.Tenant, error) {
	// Read sub from the token to resolve which Secret this handshake is for.
	// We don't trust it yet, so all the code below, up until Verify(), treats it as such.
	pre, err := agentclient.ParseUnverified(jwt)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("parse credential: %w", err))
	}

	secret, err := h.findSecretByTokenID(ctx, pre.Subject)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, err)
	}

	hmacSecret, err := extractHMACSecret(secret)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, err)
	}

	claims, err := agentclient.Verify(hmacSecret, jwt, body, 0)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("verify: %w", err))
	}
	if h.ReplayCache != nil && !h.ReplayCache.AdmitIfNew(claims.Subject, claims.ID, claims.ExpiresAt.Time) {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("replay for sub=%s jti=%s", claims.Subject, claims.ID))
	}

	tenant, err := h.getTenantBySecret(ctx, secret)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, err)
	}

	return tenant, nil
}

// doCommit is not atomic, but it is idempotent per connectionID: every
// write targets names derived from it, so a failed commit is completed
// by the caller's next retry instead of leaving a partial object behind.
func (h *Handler) doCommit(ctx context.Context, handshake *validatedHandshake) error {
	tenantConnName := buildTenantConnectionName(handshake.tenant.Name, handshake.payload.ConnectionID)
	kubeconfigSecretName := tenantConnName + "-kubeconfig"

	tenantConn, err := h.ensureTenantConnection(ctx, handshake.tenant, tenantConnName, kubeconfigSecretName)
	if err != nil {
		return httpErr(http.StatusInternalServerError, publicInternalError, err)
	}
	if err := h.writeKubeconfigSecret(ctx, tenantConn, kubeconfigSecretName, handshake.tenant.Namespace, handshake.payload); err != nil {
		return httpErr(http.StatusInternalServerError, publicInternalError, err)
	}
	if err := h.markTenantConnectionActive(ctx, tenantConn); err != nil {
		return httpErr(http.StatusInternalServerError, publicInternalError, err)
	}
	return nil
}

// buildTenantConnectionName derives a deterministic TenantConnection CR
// name from a tenant name and a connectionID. Collisions on different
// connectionIDs are bounded by a 40-bit SHA-256 prefix (~2^-40).
func buildTenantConnectionName(tenantName, connectionID string) string {
	sum := sha256.Sum256([]byte(connectionID))
	return tenantName + "-" + hex.EncodeToString(sum[:5])
}

func parseBearer(auth string) (string, error) {
	const prefix = "Bearer "
	if len(auth) <= len(prefix) || auth[:len(prefix)] != prefix {
		return "", httpErr(http.StatusForbidden, publicForbidden, fmt.Errorf("missing Bearer credential"))
	}
	return auth[len(prefix):], nil
}

func decodePayload(body []byte) (*agentclientv1.HandshakeRequest, error) {
	var payload agentclientv1.HandshakeRequest
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("parse body: %w", err))
	}
	if payload.ConnectionID == "" || payload.KcpURL == "" || payload.SAToken == "" {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("body missing connectionID, kcpURL or saToken"))
	}
	u, err := url.Parse(payload.KcpURL)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("parse kcpURL: %w", err))
	}
	if u.Scheme != "https" {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("kcpURL scheme must be https, got %q", u.Scheme))
	}
	if u.Host == "" {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("kcpURL missing host"))
	}
	if !strings.HasPrefix(u.Path, "/clusters/") {
		return nil, httpErr(http.StatusForbidden, publicInvalidCredential, fmt.Errorf("kcpURL missing cluster name"))
	}
	return &payload, nil
}

// findSecretByTokenID lists Secrets labelled with the given tokenID.
// Exactly one match is expected (the controller writes a label-unique
// Secret per Tenant); zero means unknown, more than one means an
// inconsistent cluster.
func (h *Handler) findSecretByTokenID(ctx context.Context, tokenID string) (*corev1.Secret, error) {
	var list corev1.SecretList
	if err := h.Client.List(ctx, &list, client.MatchingLabels{remotev1alpha1.TokenIDLabelKey: tokenID}); err != nil {
		return nil, fmt.Errorf("lookup Secret by tokenID label: %w", err)
	}
	switch len(list.Items) {
	case 0:
		return nil, fmt.Errorf("UnknownTenant")
	case 1:
		return &list.Items[0], nil
	default:
		return nil, fmt.Errorf("AmbiguousTenant")
	}
}

func (h *Handler) getTenantBySecret(ctx context.Context, secret *corev1.Secret) (*remotev1alpha1.Tenant, error) {
	ownerRef := metav1.GetControllerOf(secret)
	if ownerRef == nil || ownerRef.Kind != "Tenant" {
		return nil, fmt.Errorf("Secret %q has no Tenant controller owner", secret.Name)
	}
	tenant := &remotev1alpha1.Tenant{}
	if err := h.Client.Get(ctx, types.NamespacedName{Name: ownerRef.Name, Namespace: secret.Namespace}, tenant); err != nil {
		return nil, fmt.Errorf("get Tenant %q: %w", ownerRef.Name, err)
	}
	return tenant, nil
}

// extractHMACSecret parses the registration token from the Secret's data
// and returns the HMAC key bytes.
func extractHMACSecret(secret *corev1.Secret) ([]byte, error) {
	rawToken, ok := secret.Data[remotev1alpha1.RegistrationTokenSecretKey]
	if !ok || len(rawToken) == 0 {
		return nil, fmt.Errorf("Secret %q has no registration-token value", secret.Name)
	}
	parsedToken, err := agentclient.ParseToken(string(rawToken))
	if err != nil {
		return nil, fmt.Errorf("Secret %q does not parse: %w", secret.Name, err)
	}
	return parsedToken.Secret, nil
}

// ensureTenantConnection creates the TenantConnection, or returns the
// existing one (with its resourceVersion, so the status update that
// follows is accepted) when a previous handshake already created it.
func (h *Handler) ensureTenantConnection(ctx context.Context, tenant *remotev1alpha1.Tenant, tenantConnName, kubeconfigSecretName string) (*remotev1alpha1.TenantConnection, error) {
	tenantConn := &remotev1alpha1.TenantConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:      tenantConnName,
			Namespace: tenant.Namespace,
			Labels:    map[string]string{TenantLabelKey: tenant.Name},
		},
		Spec: remotev1alpha1.TenantConnectionSpec{
			TenantRef:           corev1.LocalObjectReference{Name: tenant.Name},
			KubeconfigSecretRef: &corev1.LocalObjectReference{Name: kubeconfigSecretName},
		},
	}
	if err := controllerutil.SetOwnerReference(tenant, tenantConn, h.Scheme); err != nil {
		return nil, fmt.Errorf("set owner reference on TenantConnection %q: %w", tenantConnName, err)
	}
	err := h.Client.Create(ctx, tenantConn)
	if err == nil {
		return tenantConn, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create TenantConnection %q: %w", tenantConnName, err)
	}

	existing := &remotev1alpha1.TenantConnection{}
	if err := h.Client.Get(ctx, client.ObjectKeyFromObject(tenantConn), existing); err != nil {
		return nil, fmt.Errorf("get existing TenantConnection %q: %w", tenantConnName, err)
	}
	// Guard against a name collision with another Tenant's TenantConnection.
	if existing.Spec.TenantRef.Name != tenant.Name {
		return nil, fmt.Errorf("TenantConnection %q belongs to Tenant %q, not %q", tenantConnName, existing.Spec.TenantRef.Name, tenant.Name)
	}
	return existing, nil
}

func (h *Handler) writeKubeconfigSecret(ctx context.Context, tenantConn *remotev1alpha1.TenantConnection, name, namespace string, payload *agentclientv1.HandshakeRequest) error {
	kubeconfigBytes, err := buildKubeconfig(payload)
	if err != nil {
		return fmt.Errorf("build kubeconfig: %w", err)
	}

	kcSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	if _, err := controllerutil.CreateOrUpdate(ctx, h.Client, kcSecret, func() error {
		if err := controllerutil.SetControllerReference(tenantConn, kcSecret, h.Scheme); err != nil {
			return err
		}
		if kcSecret.Labels == nil {
			kcSecret.Labels = map[string]string{}
		}
		kcSecret.Labels[KubeconfigLabelKey] = "true"
		if kcSecret.Data == nil {
			kcSecret.Data = map[string][]byte{}
		}
		kcSecret.Data[kubeconfigSecretKey] = kubeconfigBytes
		return nil
	}); err != nil {
		return fmt.Errorf("upsert kubeconfig Secret %q: %w", name, err)
	}
	return nil
}

func (h *Handler) markTenantConnectionActive(ctx context.Context, tenantConn *remotev1alpha1.TenantConnection) error {
	tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseActive
	now := metav1.Now()
	tenantConn.Status.LastRefreshed = &now
	if err := h.Client.Status().Update(ctx, tenantConn); err != nil {
		return fmt.Errorf("update TenantConnection.status for %q: %w", tenantConn.Name, err)
	}
	return nil
}

func buildKubeconfig(payload *agentclientv1.HandshakeRequest) ([]byte, error) {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters = map[string]*clientcmdapi.Cluster{
		"pm-kcp": {
			Server:                   payload.KcpURL,
			CertificateAuthorityData: []byte(payload.KcpCABundle),
		},
	}
	cfg.AuthInfos = map[string]*clientcmdapi.AuthInfo{
		"pm-sa": {Token: payload.SAToken},
	}
	cfg.Contexts = map[string]*clientcmdapi.Context{
		"pm": {Cluster: "pm-kcp", AuthInfo: "pm-sa"},
	}
	cfg.CurrentContext = "pm"
	return clientcmd.Write(*cfg)
}
