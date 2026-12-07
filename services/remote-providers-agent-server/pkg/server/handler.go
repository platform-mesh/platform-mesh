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

// Package server implements the remote providers agent's connection
// HTTP handlers.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	pmmws "go.platform-mesh.io/golang-commons/middleware"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const kubeconfigSecretKey = "kubeconfig"

// ConnectionIDPathValue is the name of the path wildcard the mux binds
// the connection ID to, e.g. "PUT /v1/connections/{connectionID}".
const ConnectionIDPathValue = "connectionID"

// maxRequestBodyBytes caps the handshake request body.
//
// The actual payload carries only the URL, a PEM CA bundle, and a k8s SA token.
const maxRequestBodyBytes = 64 << 10

// maxConnectionIDLength bounds the connection ID taken from the path. PM
// sends a Connection UID (36 characters).
const maxConnectionIDLength = 253

var errUnknownTenant = errors.New("no Tenant for tokenID")

// Handler serves PUT and DELETE on /v1/connections/{connectionID} on the
// remote provider's cluster. The caller (PM's provider-operator)
// presents a Bearer JWT signed with the HMAC key of some Tenant on this
// cluster and bound to the request's method, path and body.
//
// PUT writes the delivered kubeconfig into the Secret for that
// connection ID; DELETE removes the Secret. Both are idempotent and are
// a single write, so a failed request leaves nothing behind that a retry
// would not fix. The remote providers agent operator creates, maintains
// and deletes the TenantConnection based on that Secret.
//
// Errors are answered with an agentclientv1.ErrorResponse. Everything
// the caller must not learn goes to the logs and, once the request is
// attributed to a Tenant, to that Tenant's Events, so a provider can
// debug a failing onboarding with `kubectl describe tenant`.
//
// This type is a plain http.Handler. TLS termination, listen address,
// timeouts, and connection caps live in cmd.
type Handler struct {
	Client      client.Client
	Scheme      *runtime.Scheme
	ReplayCache *agentclient.ReplayCache
	// Recorder records Events on the Tenant a request is attributed to.
	// Optional.
	Recorder events.EventRecorder
}

// Event reasons recorded on the Tenant.
const (
	eventReasonDelivered        = "Delivered"
	eventReasonDeleted          = "Deleted"
	eventReasonDeliveryRejected = "DeliveryRejected"
	eventReasonDeliveryFailed   = "DeliveryFailed"
)

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := pmmws.GetRequestId(r.Context())
	if requestID != "" {
		w.Header().Set(agentclientv1.RequestIDHeader, requestID)
	}
	connectionID := r.PathValue(ConnectionIDPathValue)
	log := logFromRequest(r).ChildLogger("connectionID", connectionID)

	tenant, err := h.serve(w, r, connectionID)
	if tenant != nil {
		log = log.ChildLogger("tenant", tenant.Name)
		h.recordEvent(tenant, r.Method, connectionID, requestID, err)
	}
	if err != nil {
		writeError(w, log, requestID, err)
		return
	}
	log.Info().Str("method", r.Method).Msg("request served")
	w.WriteHeader(http.StatusOK)
}

// serve authenticates and handles the request. It returns the Tenant the
// request is attributed to (once the token resolves to one, even if the
// request then fails), so the caller can record an Event on it.
func (h *Handler) serve(w http.ResponseWriter, r *http.Request, connectionID string) (*remotev1alpha1.Tenant, error) {
	if connectionID == "" || len(connectionID) > maxConnectionIDLength {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("invalid connection ID"))
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("read body: %w", err))
	}
	jwt, err := parseBearer(r.Header.Get("Authorization"))
	if err != nil {
		return nil, err
	}

	// Call credentials are bound to the protocol path, without whatever
	// prefix the server is mounted under.
	path := agentclient.ConnectionPath(agentclient.V1, connectionID)
	tenant, err := h.authenticate(r.Context(), jwt, r.Method, path, body)
	if err != nil {
		return tenant, err
	}

	switch r.Method {
	case http.MethodPut:
		err = h.putConnection(r.Context(), tenant, connectionID, body)
	case http.MethodDelete:
		err = h.deleteConnection(r.Context(), tenant, connectionID)
	default:
		err = httpErr(http.StatusMethodNotAllowed, agentclientv1.ReasonInvalidRequest, fmt.Errorf("method %s not allowed", r.Method))
	}
	return tenant, err
}

// authenticate resolves the call credential's tokenID to a Tenant and
// verifies the credential against it. The Tenant is returned as soon as
// it is resolved, also when verification then fails.
func (h *Handler) authenticate(ctx context.Context, jwt, method, path string, body []byte) (*remotev1alpha1.Tenant, error) {
	// Read sub from the token to resolve which Secret this request is for.
	// We don't trust it yet, so all the code below, up until Verify(), treats it as such.
	pre, err := agentclient.ParseUnverified(jwt)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonInvalidCredential, fmt.Errorf("parse credential: %w", err))
	}

	secret, err := h.findSecretByTokenID(ctx, pre.Subject)
	if errors.Is(err, errUnknownTenant) {
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("tokenID %q: %w", pre.Subject, err))
	}
	if err != nil {
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("tokenID %q: %w", pre.Subject, err))
	}

	tenant, err := h.getTenantBySecret(ctx, secret)
	if err != nil {
		return nil, err
	}

	hmacSecret, err := extractHMACSecret(secret)
	if err != nil {
		return tenant, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, err)
	}

	claims, err := agentclient.Verify(hmacSecret, jwt, method, path, body, 0)
	if errors.Is(err, agentclient.ErrCredExpired) {
		return tenant, httpErr(http.StatusForbidden, agentclientv1.ReasonCredentialExpired, describeValidity(pre))
	}
	if err != nil {
		return tenant, httpErr(http.StatusForbidden, agentclientv1.ReasonInvalidCredential, fmt.Errorf("verify: %w", err))
	}
	if h.ReplayCache != nil && !h.ReplayCache.AdmitIfNew(claims.Subject, claims.ID, claims.ExpiresAt.Time) {
		return tenant, httpErr(http.StatusForbidden, agentclientv1.ReasonInvalidCredential, fmt.Errorf("replayed credential jti=%s", claims.ID))
	}
	return tenant, nil
}

// describeValidity explains an expired call credential in terms of this
// server's clock, so a provider can spot clock skew.
func describeValidity(claims agentclient.CallClaims) error {
	now := time.Now()
	var parts []string
	if claims.IssuedAt != nil {
		parts = append(parts, "issued "+relative(claims.IssuedAt.Sub(now)))
	}
	if claims.ExpiresAt != nil {
		parts = append(parts, "expiring "+relative(claims.ExpiresAt.Sub(now)))
	}
	return fmt.Errorf("call credential %s, relative to this server's clock (allowed skew %s)",
		strings.Join(parts, ", "), agentclient.DefaultCallCredentialSkew)
}

func relative(d time.Duration) string {
	d = d.Round(time.Second)
	if d < 0 {
		return (-d).String() + " ago"
	}
	return d.String() + " in the future"
}

// recordEvent records the outcome of a request on its Tenant.
func (h *Handler) recordEvent(tenant *remotev1alpha1.Tenant, method, connectionID, requestID string, err error) {
	if h.Recorder == nil {
		return
	}
	action := "Deliver"
	reason := eventReasonDelivered
	if method == http.MethodDelete {
		action = "Delete"
		reason = eventReasonDeleted
	}
	if err == nil {
		h.Recorder.Eventf(tenant, nil, corev1.EventTypeNormal, reason, action,
			"Connection %q: %s succeeded; request-id %s", connectionID, strings.ToLower(action), requestID)
		return
	}
	he := asHTTPError(err)
	reason = eventReasonDeliveryRejected
	if he.code >= http.StatusInternalServerError {
		reason = eventReasonDeliveryFailed
	}
	h.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, reason, action,
		"Connection %q: %s; request-id %s", connectionID, he.Error(), requestID)
}

// putConnection writes the delivered kubeconfig into the connection's
// Secret, creating it if needed.
func (h *Handler) putConnection(ctx context.Context, tenant *remotev1alpha1.Tenant, connectionID string, body []byte) error {
	payload, err := decodePayload(body)
	if err != nil {
		return err
	}
	kubeconfigBytes, err := buildKubeconfig(payload)
	if err != nil {
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("build kubeconfig: %w", err))
	}

	tenantConnName := buildTenantConnectionName(tenant.Name, connectionID)
	kcSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:      kubeconfigSecretName(tenantConnName),
		Namespace: tenant.Namespace,
	}}
	if _, err := controllerutil.CreateOrUpdate(ctx, h.Client, kcSecret, func() error {
		if !kcSecret.CreationTimestamp.IsZero() && kcSecret.Labels[remotev1alpha1.TenantLabelKey] != tenant.Name {
			return fmt.Errorf("Secret %q belongs to Tenant %q, not %q", kcSecret.Name, kcSecret.Labels[remotev1alpha1.TenantLabelKey], tenant.Name)
		}
		// Owned by the Tenant, so deleting the Tenant (offboarding)
		// removes it.
		if err := controllerutil.SetControllerReference(tenant, kcSecret, h.Scheme); err != nil {
			return err
		}
		if kcSecret.Labels == nil {
			kcSecret.Labels = map[string]string{}
		}
		kcSecret.Labels[remotev1alpha1.KubeconfigLabelKey] = "true"
		kcSecret.Labels[remotev1alpha1.TenantLabelKey] = tenant.Name
		kcSecret.Labels[remotev1alpha1.TenantConnectionLabelKey] = tenantConnName
		if kcSecret.Data == nil {
			kcSecret.Data = map[string][]byte{}
		}
		kcSecret.Data[kubeconfigSecretKey] = kubeconfigBytes
		return nil
	}); err != nil {
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("upsert kubeconfig Secret %q: %w", kcSecret.Name, err))
	}
	return nil
}

// deleteConnection removes the connection's Secret. A missing Secret is
// success, so retries and DELETEs for never-delivered connections are
// fine.
func (h *Handler) deleteConnection(ctx context.Context, tenant *remotev1alpha1.Tenant, connectionID string) error {
	kcSecret := &corev1.Secret{}
	key := types.NamespacedName{
		Name:      kubeconfigSecretName(buildTenantConnectionName(tenant.Name, connectionID)),
		Namespace: tenant.Namespace,
	}
	if err := h.Client.Get(ctx, key, kcSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("get kubeconfig Secret %q: %w", key.Name, err))
	}
	if kcSecret.Labels[remotev1alpha1.TenantLabelKey] != tenant.Name {
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError,
			fmt.Errorf("Secret %q belongs to Tenant %q, not %q", key.Name, kcSecret.Labels[remotev1alpha1.TenantLabelKey], tenant.Name))
	}
	if err := h.Client.Delete(ctx, kcSecret, client.Preconditions{UID: &kcSecret.UID}); client.IgnoreNotFound(err) != nil {
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("delete kubeconfig Secret %q: %w", key.Name, err))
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

func kubeconfigSecretName(tenantConnName string) string {
	return tenantConnName + "-kubeconfig"
}

func parseBearer(auth string) (string, error) {
	const prefix = "Bearer "
	if len(auth) <= len(prefix) || auth[:len(prefix)] != prefix {
		return "", httpErr(http.StatusForbidden, agentclientv1.ReasonInvalidCredential, fmt.Errorf("missing Bearer credential"))
	}
	return auth[len(prefix):], nil
}

func decodePayload(body []byte) (*agentclientv1.HandshakeRequest, error) {
	var payload agentclientv1.HandshakeRequest
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("parse body: %w", err))
	}
	if payload.KcpURL == "" || payload.SAToken == "" {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("body missing kcpURL or saToken"))
	}
	u, err := url.Parse(payload.KcpURL)
	if err != nil {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("parse kcpURL: %w", err))
	}
	if u.Scheme != "https" {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("kcpURL scheme must be https, got %q", u.Scheme))
	}
	if u.Host == "" {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("kcpURL missing host"))
	}
	if !strings.HasPrefix(u.Path, "/clusters/") {
		return nil, httpErr(http.StatusBadRequest, agentclientv1.ReasonInvalidRequest, fmt.Errorf("kcpURL missing cluster name"))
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
		return nil, errUnknownTenant
	case 1:
		return &list.Items[0], nil
	default:
		return nil, fmt.Errorf("AmbiguousTenant")
	}
}

// getTenantBySecret returns the Tenant owning the registration token
// Secret. A Tenant that is gone or being deleted is offboarded, so the
// token counts as unknown.
func (h *Handler) getTenantBySecret(ctx context.Context, secret *corev1.Secret) (*remotev1alpha1.Tenant, error) {
	ownerRef := metav1.GetControllerOf(secret)
	if ownerRef == nil || ownerRef.Kind != "Tenant" {
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError,
			fmt.Errorf("Secret %q has no Tenant controller owner", secret.Name))
	}
	tenant := &remotev1alpha1.Tenant{}
	if err := h.Client.Get(ctx, types.NamespacedName{Name: ownerRef.Name, Namespace: secret.Namespace}, tenant); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("Tenant %q is gone", ownerRef.Name))
		}
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("get Tenant %q: %w", ownerRef.Name, err))
	}
	if !tenant.DeletionTimestamp.IsZero() {
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("Tenant %q is being deleted", tenant.Name))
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
