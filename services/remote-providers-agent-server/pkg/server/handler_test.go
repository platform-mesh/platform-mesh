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

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	pmmws "go.platform-mesh.io/golang-commons/middleware"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/events"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// agentNamespace is the namespace of the registration token and
// kubeconfig Secrets.
const agentNamespace = "agent-system"

func newServerScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	sch := runtime.NewScheme()
	if err := corev1.AddToScheme(sch); err != nil {
		t.Fatalf("add corev1: %v", err)
	}
	if err := remotev1alpha1.AddToScheme(sch); err != nil {
		t.Fatalf("add remote.providers/v1alpha1: %v", err)
	}
	return sch
}

type testTenant struct {
	tenant     *remotev1alpha1.Tenant
	tokenSecr  *corev1.Secret // token Secret
	hmacSecret []byte
	tokenID    string
}

func newTenant(t *testing.T) testTenant {
	t.Helper()
	tok := agentclient.Token{
		TokenID: "id-xyz",
		Secret:  []byte("hmac-key-material-32-bytes-------"),
	}
	tenant := &remotev1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: "customer", UID: "customer-uid"},
		Status:     remotev1alpha1.TenantStatus{TokenID: tok.TokenID},
	}
	ctrlTrue := true
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      remotev1alpha1.RegistrationTokenSecretName("customer"),
			Namespace: agentNamespace,
			Labels:    map[string]string{remotev1alpha1.TokenIDLabelKey: tok.TokenID},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: remotev1alpha1.SchemeGroupVersion.String(),
				Kind:       "Tenant",
				Name:       tenant.Name,
				UID:        tenant.UID,
				Controller: &ctrlTrue,
			}},
		},
		Data: map[string][]byte{remotev1alpha1.RegistrationTokenSecretKey: []byte(tok.String())},
	}
	return testTenant{tenant: tenant, tokenSecr: secret, hmacSecret: tok.Secret, tokenID: tok.TokenID}
}

func newHandler(t *testing.T, ti testTenant) *Handler {
	t.Helper()
	sch := newServerScheme(t)
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion, remotev1alpha1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	mapper.Add(remotev1alpha1.SchemeGroupVersion.WithKind("Tenant"), meta.RESTScopeRoot)
	mapper.Add(remotev1alpha1.SchemeGroupVersion.WithKind("TenantConnection"), meta.RESTScopeRoot)
	cl := fake.NewClientBuilder().
		WithScheme(sch).
		WithRESTMapper(mapper).
		WithIndex(&remotev1alpha1.Tenant{}, TenantTokenIDField, TenantTokenID).
		WithObjects(ti.tenant, ti.tokenSecr).
		Build()
	return &Handler{
		Client:    cl,
		Scheme:    sch,
		Namespace: agentNamespace,
		Recorder:  events.NewFakeRecorder(10),
	}
}

// newServer mounts h the way cmd does, so PathValue is populated, behind
// the request-ID middleware.
func newServer(t *testing.T, h *Handler) *httptest.Server {
	t.Helper()
	pattern := agentclient.ConnectionsPath(agentclient.V1) + "{" + ConnectionIDPathValue + "}"
	mux := http.NewServeMux()
	mux.Handle(http.MethodPut+" "+pattern, h)
	mux.Handle(http.MethodDelete+" "+pattern, h)
	srv := httptest.NewServer(pmmws.SetRequestId()(mux))
	t.Cleanup(srv.Close)
	return srv
}

// recordedEvents drains the Events the handler recorded so far.
func recordedEvents(h *Handler) []string {
	var out []string
	ch := h.Recorder.(*events.FakeRecorder).Events
	for {
		select {
		case e := <-ch:
			out = append(out, e)
		default:
			return out
		}
	}
}

func payloadBody(t *testing.T, saToken string) []byte {
	t.Helper()
	b, err := json.Marshal(agentclientv1.HandshakeRequest{KcpURL: "https://kcp.pm.example/clusters/root", KcpCABundle: "ca-pem", SAToken: saToken})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sign(t *testing.T, ti testTenant, method, connectionID string, body []byte) string {
	t.Helper()
	jwt, err := agentclient.SignCallCredential(ti.hmacSecret, ti.tokenID, method, agentclient.ConnectionPath(agentclient.V1, connectionID), body)
	if err != nil {
		t.Fatal(err)
	}
	return jwt
}

// do sends the request and returns status code and body.
func do(t *testing.T, srv *httptest.Server, method, connectionID, jwt string, body []byte) (int, string) {
	t.Helper()
	resp := doRaw(t, srv, method, connectionID, jwt, body, "")
	respBody, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(respBody))
}

func doRaw(t *testing.T, srv *httptest.Server, method, connectionID, jwt string, body []byte, requestID string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+agentclient.ConnectionPath(agentclient.V1, connectionID), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Content-Type", "application/json")
	if requestID != "" {
		req.Header.Set(agentclientv1.RequestIDHeader, requestID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// decodeError asserts an ErrorResponse body and returns it.
func decodeError(t *testing.T, resp *http.Response) agentclientv1.ErrorResponse {
	t.Helper()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	var er agentclientv1.ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&er); err != nil {
		t.Fatalf("decode ErrorResponse: %v", err)
	}
	return er
}

func put(t *testing.T, srv *httptest.Server, ti testTenant, connectionID, saToken string) (int, string) {
	t.Helper()
	body := payloadBody(t, saToken)
	return do(t, srv, http.MethodPut, connectionID, sign(t, ti, http.MethodPut, connectionID, body), body)
}

func del(t *testing.T, srv *httptest.Server, ti testTenant, connectionID string) (int, string) {
	t.Helper()
	return do(t, srv, http.MethodDelete, connectionID, sign(t, ti, http.MethodDelete, connectionID, nil), nil)
}

func listKubeconfigSecrets(t *testing.T, h *Handler) []corev1.Secret {
	t.Helper()
	var list corev1.SecretList
	if err := h.Client.List(context.Background(), &list, ctrlruntimeclient.HasLabels{remotev1alpha1.KubeconfigLabelKey}); err != nil {
		t.Fatalf("list Secrets: %v", err)
	}
	return list.Items
}

func kubeconfigToken(t *testing.T, s *corev1.Secret) string {
	t.Helper()
	cfg, err := clientcmd.Load(s.Data[kubeconfigSecretKey])
	if err != nil {
		t.Fatalf("parse kubeconfig: %v", err)
	}
	return cfg.AuthInfos["pm-sa"].Token
}

func TestPut_WritesOnlyTheKubeconfigSecret(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := newServer(t, h)

	if code, body := put(t, srv, ti, "conn-a", "sa-token-value"); code != http.StatusOK {
		t.Fatalf("PUT = %d %q, want 200", code, body)
	}

	secrets := listKubeconfigSecrets(t, h)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 kubeconfig Secret, got %d", len(secrets))
	}
	s := &secrets[0]
	tenantConnName := buildTenantConnectionName("customer", "conn-a")
	if s.Name != kubeconfigSecretName(tenantConnName) || s.Namespace != agentNamespace {
		t.Errorf("Secret = %s/%s, want %s/%s", s.Namespace, s.Name, agentNamespace, kubeconfigSecretName(tenantConnName))
	}
	if s.Labels[remotev1alpha1.TenantLabelKey] != "customer" {
		t.Errorf("tenant label = %q, want customer", s.Labels[remotev1alpha1.TenantLabelKey])
	}
	if s.Labels[remotev1alpha1.TenantConnectionLabelKey] != tenantConnName {
		t.Errorf("tenant-connection label = %q, want %q", s.Labels[remotev1alpha1.TenantConnectionLabelKey], tenantConnName)
	}
	if owner := metav1.GetControllerOf(s); owner == nil || owner.Kind != "Tenant" || owner.Name != "customer" {
		t.Errorf("controller owner = %+v, want Tenant customer", owner)
	}
	cfg, err := clientcmd.Load(s.Data[kubeconfigSecretKey])
	if err != nil {
		t.Fatalf("parse kubeconfig: %v", err)
	}
	if cfg.Clusters["pm-kcp"].Server != "https://kcp.pm.example/clusters/root" {
		t.Errorf("kubeconfig server mismatch")
	}
	if cfg.AuthInfos["pm-sa"].Token != "sa-token-value" {
		t.Errorf("kubeconfig SA token mismatch")
	}

	// TenantConnections are the operator's job.
	var tcs remotev1alpha1.TenantConnectionList
	if err := h.Client.List(context.Background(), &tcs); err != nil {
		t.Fatalf("list TenantConnections: %v", err)
	}
	if len(tcs.Items) != 0 {
		t.Errorf("handler created %d TenantConnections, want 0", len(tcs.Items))
	}
}

// TestPut_IdempotentPerConnectionID covers repeated deliveries:
// PUTs for the same connection ID (each with a fresh call credential)
// update one Secret, a different connection ID gets its own.
func TestPut_IdempotentPerConnectionID(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := newServer(t, h)

	for _, saToken := range []string{"token-1", "token-2"} {
		if code, body := put(t, srv, ti, "conn-a", saToken); code != http.StatusOK {
			t.Fatalf("PUT %s = %d %q, want 200", saToken, code, body)
		}
	}
	secrets := listKubeconfigSecrets(t, h)
	if len(secrets) != 1 {
		t.Fatalf("after two PUTs: %d Secrets, want 1", len(secrets))
	}
	if got := kubeconfigToken(t, &secrets[0]); got != "token-2" {
		t.Errorf("kubeconfig token = %q, want token-2", got)
	}

	if code, body := put(t, srv, ti, "conn-b", "token-b"); code != http.StatusOK {
		t.Fatalf("PUT conn-b = %d %q, want 200", code, body)
	}
	if n := len(listKubeconfigSecrets(t, h)); n != 2 {
		t.Errorf("after second connection: %d Secrets, want 2", n)
	}
}

func TestDelete_RemovesSecretAndIsIdempotent(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := newServer(t, h)

	if code, body := put(t, srv, ti, "conn-a", "t"); code != http.StatusOK {
		t.Fatalf("PUT = %d %q, want 200", code, body)
	}
	if code, body := put(t, srv, ti, "conn-b", "t"); code != http.StatusOK {
		t.Fatalf("PUT = %d %q, want 200", code, body)
	}

	for i := range 2 {
		if code, body := del(t, srv, ti, "conn-a"); code != http.StatusOK {
			t.Fatalf("DELETE #%d = %d %q, want 200", i+1, code, body)
		}
	}
	secrets := listKubeconfigSecrets(t, h)
	if len(secrets) != 1 || secrets[0].Labels[remotev1alpha1.TenantConnectionLabelKey] != buildTenantConnectionName("customer", "conn-b") {
		t.Errorf("after DELETE conn-a: Secrets = %v, want only conn-b's", secrets)
	}
}

func TestRejections(t *testing.T) {
	ti := newTenant(t)
	body := payloadBody(t, "t")
	path := agentclient.ConnectionPath(agentclient.V1, "conn-a")

	expiredJWT := func() string {
		now := time.Now()
		claims := agentclient.CallClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				Subject:   ti.tokenID,
				IssuedAt:  jwt.NewNumericDate(now.Add(-2 * time.Hour)),
				ExpiresAt: jwt.NewNumericDate(now.Add(-1 * time.Hour)),
			},
			Method: http.MethodPut,
			Path:   path,
		}
		raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(ti.hmacSecret)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	tests := []struct {
		name       string
		method     string
		jwt        func() string
		body       []byte
		wantCode   int
		wantReason string
		// wantEvent is a substring of the Tenant Event, or "" when the
		// request cannot be attributed to the Tenant.
		wantEvent string
	}{
		{
			name:   "unknown token",
			method: http.MethodPut,
			jwt: func() string {
				jwt, _ := agentclient.SignCallCredential([]byte("other"), "unknown", http.MethodPut, path, body)
				return jwt
			},
			body:       body,
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonUnknownToken,
		},
		{
			name:   "wrong secret",
			method: http.MethodPut,
			jwt: func() string {
				jwt, _ := agentclient.SignCallCredential([]byte("wrong-secret"), ti.tokenID, http.MethodPut, path, body)
				return jwt
			},
			body:       body,
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonInvalidCredential,
			wantEvent:  "DeliveryRejected",
		},
		{
			name:       "expired credential",
			method:     http.MethodPut,
			jwt:        expiredJWT,
			body:       body,
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonCredentialExpired,
			wantEvent:  "relative to this server's clock",
		},
		{
			name:       "PUT credential used for DELETE",
			method:     http.MethodDelete,
			jwt:        func() string { return sign(t, ti, http.MethodPut, "conn-a", nil) },
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonInvalidCredential,
			wantEvent:  "DeliveryRejected",
		},
		{
			name:       "credential for another connection",
			method:     http.MethodPut,
			jwt:        func() string { return sign(t, ti, http.MethodPut, "conn-b", body) },
			body:       body,
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonInvalidCredential,
			wantEvent:  "DeliveryRejected",
		},
		{
			name:       "missing bearer",
			method:     http.MethodPut,
			jwt:        func() string { return "" },
			body:       body,
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonInvalidCredential,
		},
		{
			name:       "body missing kcpURL",
			method:     http.MethodPut,
			jwt:        func() string { return sign(t, ti, http.MethodPut, "conn-a", []byte(`{"saToken":"t"}`)) },
			body:       []byte(`{"saToken":"t"}`),
			wantCode:   http.StatusBadRequest,
			wantReason: agentclientv1.ReasonInvalidRequest,
			wantEvent:  "DeliveryRejected",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(t, ti)
			srv := newServer(t, h)
			resp := doRaw(t, srv, tc.method, "conn-a", tc.jwt(), tc.body, "rid-123")
			if resp.StatusCode != tc.wantCode {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.wantCode)
			}
			if got := resp.Header.Get(agentclientv1.RequestIDHeader); got != "rid-123" {
				t.Errorf("%s header = %q, want rid-123", agentclientv1.RequestIDHeader, got)
			}
			er := decodeError(t, resp)
			if er.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", er.Reason, tc.wantReason)
			}
			if er.Message == "" || er.RequestID != "rid-123" {
				t.Errorf("ErrorResponse = %+v, want a message and requestID rid-123", er)
			}
			if n := len(listKubeconfigSecrets(t, h)); n != 0 {
				t.Errorf("rejected request left %d Secrets", n)
			}

			evs := recordedEvents(h)
			if tc.wantEvent == "" {
				if len(evs) != 0 {
					t.Errorf("events = %v, want none", evs)
				}
				return
			}
			if len(evs) != 1 || !strings.Contains(evs[0], "Warning") || !strings.Contains(evs[0], tc.wantEvent) {
				t.Errorf("events = %v, want one Warning containing %q", evs, tc.wantEvent)
			}
		})
	}
}

// TestRegistrationTokenSecretRejections covers a Tenant that resolves
// but whose registration token Secret does not back the credential.
func TestRegistrationTokenSecretRejections(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(ti testTenant)
		wantCode   int
		wantReason string
	}{
		{
			name:       "Secret gone",
			mutate:     func(ti testTenant) { ti.tokenSecr.Name = "elsewhere" },
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonUnknownToken,
		},
		{
			name:       "Secret in another namespace",
			mutate:     func(ti testTenant) { ti.tokenSecr.Namespace = "default" },
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonUnknownToken,
		},
		{
			name:       "token rotated",
			mutate:     func(ti testTenant) { ti.tokenSecr.Labels[remotev1alpha1.TokenIDLabelKey] = "id-new" },
			wantCode:   http.StatusForbidden,
			wantReason: agentclientv1.ReasonUnknownToken,
		},
		{
			name:       "Secret controlled by another Tenant",
			mutate:     func(ti testTenant) { ti.tokenSecr.OwnerReferences[0].UID = "other-uid" },
			wantCode:   http.StatusInternalServerError,
			wantReason: agentclientv1.ReasonInternalError,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ti := newTenant(t)
			tc.mutate(ti)
			h := newHandler(t, ti)
			srv := newServer(t, h)

			body := payloadBody(t, "t")
			resp := doRaw(t, srv, http.MethodPut, "conn-a", sign(t, ti, http.MethodPut, "conn-a", body), body, "")
			if resp.StatusCode != tc.wantCode {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.wantCode)
			}
			if er := decodeError(t, resp); er.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", er.Reason, tc.wantReason)
			}
			if n := len(listKubeconfigSecrets(t, h)); n != 0 {
				t.Errorf("rejected request left %d Secrets", n)
			}
			// The Tenant resolved, so the provider sees why on it.
			if evs := recordedEvents(h); len(evs) != 1 || !strings.Contains(evs[0], "Warning") {
				t.Errorf("events = %v, want one Warning", evs)
			}
		})
	}
}

func TestPut_TenantBeingDeleted_UnknownToken(t *testing.T) {
	ti := newTenant(t)
	now := metav1.Now()
	ti.tenant.DeletionTimestamp = &now
	ti.tenant.Finalizers = []string{"test/hold"}
	h := newHandler(t, ti)
	srv := newServer(t, h)

	body := payloadBody(t, "t")
	resp := doRaw(t, srv, http.MethodPut, "conn-a", sign(t, ti, http.MethodPut, "conn-a", body), body, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
	if er := decodeError(t, resp); er.Reason != agentclientv1.ReasonUnknownToken {
		t.Errorf("reason = %q, want %q", er.Reason, agentclientv1.ReasonUnknownToken)
	}
	if n := len(listKubeconfigSecrets(t, h)); n != 0 {
		t.Errorf("PUT for a deleting Tenant wrote %d Secrets", n)
	}
}

func TestPut_EchoesRequestIDAndRecordsEvent(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := newServer(t, h)

	body := payloadBody(t, "t")
	resp := doRaw(t, srv, http.MethodPut, "conn-a", sign(t, ti, http.MethodPut, "conn-a", body), body, "rid-ok")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get(agentclientv1.RequestIDHeader); got != "rid-ok" {
		t.Errorf("%s header = %q, want rid-ok", agentclientv1.RequestIDHeader, got)
	}
	evs := recordedEvents(h)
	if len(evs) != 1 || !strings.Contains(evs[0], "Normal") || !strings.Contains(evs[0], "Delivered") {
		t.Errorf("events = %v, want one Normal Delivered", evs)
	}
}
