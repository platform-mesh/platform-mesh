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
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const kubeconfigSecretKey = "kubeconfig"

// ConnectionIDPathValue is the name of the path wildcard the mux binds
// the connection ID to, e.g. "PUT /v1/connections/{connectionID}".
const ConnectionIDPathValue = "connectionID"

// maxRequestBodyBytes caps the request body, which carries a URL, a CA bundle
// and a token.
const maxRequestBodyBytes = 64 << 10

// maxConnectionIDLength bounds the connection ID taken from the path. PM
// sends a Connection UID (36 characters).
const maxConnectionIDLength = 253

// TenantTokenIDField indexes Tenants by status.tokenID, so a call
// credential's subject resolves to its Tenant without listing Secrets.
const TenantTokenIDField = "status.tokenID"

// TenantTokenID is the index function for TenantTokenIDField.
func TenantTokenID(obj ctrlruntimeclient.Object) []string {
	tenant, ok := obj.(*remotev1alpha1.Tenant)
	if !ok || tenant.Status.TokenID == "" {
		return nil
	}
	return []string{tenant.Status.TokenID}
}

// Handler serves PUT and DELETE on /v1/connections/{connectionID}. The
// caller, provider-operator, authenticates with a JWT signed with a Tenant's
// registration token and bound to the request's method, path and body.
//
// PUT writes the delivered kubeconfig into the connection's Secret; DELETE
// removes it. Both are idempotent. The agent operator creates and deletes the
// TenantConnection that goes with the Secret.
//
// Errors are answered with an agentclientv1.ErrorResponse. The details go to
// the logs, with the request ID, and, once the request is attributed to a
// Tenant, to its Events.
type Handler struct {
	// Client must index Tenants by TenantTokenIDField.
	Client ctrlruntimeclient.Client
	Scheme *runtime.Scheme
	// Namespace holds the registration token and kubeconfig Secrets.
	Namespace string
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
		h.recordEvent(tenant, r.Method, connectionID, err)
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
	token, err := parseBearer(r.Header.Get("Authorization"))
	if err != nil {
		return nil, err
	}

	// Call credentials are bound to the protocol path, without whatever
	// prefix the server is mounted under.
	path := agentclient.ConnectionPath(agentclient.V1, connectionID)
	tenant, err := h.authenticate(r.Context(), token, r.Method, path, body)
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
func (h *Handler) authenticate(ctx context.Context, token, method, path string, body []byte) (*remotev1alpha1.Tenant, error) {
	// sub is not verified yet: it only selects the Tenant whose key Verify
	// checks the token with.
	pre, err := agentclient.ParseUnverified(token)
	if err != nil {
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonInvalidCredential, fmt.Errorf("parse credential: %w", err))
	}

	tenant, err := h.findTenantByTokenID(ctx, pre.Subject)
	if err != nil {
		return nil, err
	}
	secret, err := h.getRegistrationTokenSecret(ctx, tenant, pre.Subject)
	if err != nil {
		return tenant, err
	}

	hmacSecret, err := extractHMACSecret(secret)
	if err != nil {
		return tenant, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, err)
	}

	_, err = agentclient.Verify(hmacSecret, token, method, path, body, 0)
	if errors.Is(err, agentclient.ErrCredExpired) {
		return tenant, httpErr(http.StatusForbidden, agentclientv1.ReasonCredentialExpired, describeValidity(pre))
	}
	if err != nil {
		return tenant, httpErr(http.StatusForbidden, agentclientv1.ReasonInvalidCredential, fmt.Errorf("verify: %w", err))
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
//
// The request ID is left out: Events for a Tenant are aggregated by reason,
// so they would only show the first request's ID.
func (h *Handler) recordEvent(tenant *remotev1alpha1.Tenant, method, connectionID string, err error) {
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
			"Connection %q: %s succeeded", connectionID, strings.ToLower(action))
		return
	}
	he := asHTTPError(err)
	reason = eventReasonDeliveryRejected
	if he.code >= http.StatusInternalServerError {
		reason = eventReasonDeliveryFailed
	}
	h.Recorder.Eventf(tenant, nil, corev1.EventTypeWarning, reason, action,
		"Connection %q: %s", connectionID, he.Error())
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
		Namespace: h.Namespace,
	}}
	if _, err := controllerutil.CreateOrUpdate(ctx, h.Client, kcSecret, func() error {
		if !kcSecret.CreationTimestamp.IsZero() && kcSecret.Labels[remotev1alpha1.TenantLabelKey] != tenant.Name {
			return fmt.Errorf("secret %q belongs to Tenant %q, not %q", kcSecret.Name, kcSecret.Labels[remotev1alpha1.TenantLabelKey], tenant.Name)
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
		Namespace: h.Namespace,
	}
	if err := h.Client.Get(ctx, key, kcSecret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("get kubeconfig Secret %q: %w", key.Name, err))
	}
	if kcSecret.Labels[remotev1alpha1.TenantLabelKey] != tenant.Name {
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError,
			fmt.Errorf("secret %q belongs to Tenant %q, not %q", key.Name, kcSecret.Labels[remotev1alpha1.TenantLabelKey], tenant.Name))
	}
	if err := h.Client.Delete(ctx, kcSecret, ctrlruntimeclient.Preconditions{UID: &kcSecret.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
		return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("delete kubeconfig Secret %q: %w", key.Name, err))
	}
	return nil
}

// buildTenantConnectionName returns the TenantConnection name for a
// connection: the Tenant's name and the first 10 hex characters of the
// connection ID's SHA-256.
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

// findTenantByTokenID returns the Tenant whose registration token has
// tokenID. A Tenant that is being deleted is offboarded, so the token
// counts as unknown.
func (h *Handler) findTenantByTokenID(ctx context.Context, tokenID string) (*remotev1alpha1.Tenant, error) {
	var list remotev1alpha1.TenantList
	if err := h.Client.List(ctx, &list, ctrlruntimeclient.MatchingFields{TenantTokenIDField: tokenID}); err != nil {
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("list Tenants by tokenID %q: %w", tokenID, err))
	}
	switch len(list.Items) {
	case 0:
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("no Tenant for tokenID %q", tokenID))
	case 1:
	default:
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("%d Tenants have tokenID %q", len(list.Items), tokenID))
	}
	tenant := &list.Items[0]
	if !tenant.DeletionTimestamp.IsZero() {
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("tenant %q is being deleted", tenant.Name))
	}
	return tenant, nil
}

// getRegistrationTokenSecret returns the Tenant's registration token
// Secret. A Secret that is gone or holds another token means the token
// was rotated, so tokenID counts as unknown.
func (h *Handler) getRegistrationTokenSecret(ctx context.Context, tenant *remotev1alpha1.Tenant, tokenID string) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Name: remotev1alpha1.RegistrationTokenSecretName(tenant.Name), Namespace: h.Namespace}
	if err := h.Client.Get(ctx, key, secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("registration token Secret %q is gone", key.Name))
		}
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, fmt.Errorf("get registration token Secret %q: %w", key.Name, err))
	}
	if secret.Labels[remotev1alpha1.TokenIDLabelKey] != tokenID {
		return nil, httpErr(http.StatusForbidden, agentclientv1.ReasonUnknownToken, fmt.Errorf("tokenID %q has been rotated", tokenID))
	}
	if owner := metav1.GetControllerOf(secret); owner == nil || owner.UID != tenant.UID {
		return nil, httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError,
			fmt.Errorf("secret %q is not controlled by Tenant %q", key.Name, tenant.Name))
	}
	return secret, nil
}

// extractHMACSecret parses the registration token from the Secret's data
// and returns the HMAC key bytes.
func extractHMACSecret(secret *corev1.Secret) ([]byte, error) {
	rawToken, ok := secret.Data[remotev1alpha1.RegistrationTokenSecretKey]
	if !ok || len(rawToken) == 0 {
		return nil, fmt.Errorf("secret %q has no registration-token value", secret.Name)
	}
	parsedToken, err := agentclient.ParseToken(string(rawToken))
	if err != nil {
		return nil, fmt.Errorf("secret %q does not parse: %w", secret.Name, err)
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
