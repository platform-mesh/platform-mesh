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
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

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
		ObjectMeta: metav1.ObjectMeta{Name: "customer", Namespace: "default", UID: "customer-uid"},
		Status:     remotev1alpha1.TenantStatus{TokenID: tok.TokenID},
	}
	ctrlTrue := true
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "customer-registration-token",
			Namespace: "default",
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
	cl := fake.NewClientBuilder().
		WithScheme(sch).
		WithObjects(ti.tenant, ti.tokenSecr).
		WithStatusSubresource(&remotev1alpha1.TenantConnection{}).
		Build()
	return &Handler{
		Client:      cl,
		Scheme:      sch,
		ReplayCache: agentclient.NewReplayCache(0),
	}
}

func doPost(t *testing.T, srv *httptest.Server, jwt string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/connect", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestHandler_200_CreatesTenantConnectionAndKubeconfig(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := httptest.NewServer(h)
	defer srv.Close()

	payload := agentclientv1.HandshakeRequest{
		ConnectionID: "conn-uid",
		KcpURL:      "https://kcp.pm.example/clusters/root",
		KcpCABundle: "ca-pem",
		SAToken:     "sa-token-value",
	}
	body, _ := json.Marshal(payload)
	jwt, err := agentclient.SignCallCredential(ti.hmacSecret, ti.tokenID, body, 0)
	if err != nil {
		t.Fatal(err)
	}

	resp := doPost(t, srv, jwt, body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// TenantConnection CR was created.
	var tenantConnList remotev1alpha1.TenantConnectionList
	if err := h.Client.List(context.Background(), &tenantConnList); err != nil {
		t.Fatalf("list TenantConnection: %v", err)
	}
	if len(tenantConnList.Items) != 1 {
		t.Fatalf("expected 1 TenantConnection, got %d", len(tenantConnList.Items))
	}
	tenantConn := &tenantConnList.Items[0]
	if tenantConn.Spec.TenantRef.Name != "customer" {
		t.Errorf("TenantConnection.spec.tenantRef = %q, want customer", tenantConn.Spec.TenantRef.Name)
	}
	if tenantConn.Status.Phase != remotev1alpha1.TenantConnectionPhaseActive {
		t.Errorf("TenantConnection.status.phase = %q, want Active", tenantConn.Status.Phase)
	}

	// Kubeconfig Secret was created and is a parseable kubeconfig.
	kcName := tenantConn.Spec.KubeconfigSecretRef.Name
	kcSecret := &corev1.Secret{}
	if err := h.Client.Get(context.Background(), types.NamespacedName{Name: kcName, Namespace: "default"}, kcSecret); err != nil {
		t.Fatalf("get kubeconfig Secret %q: %v", kcName, err)
	}
	kcBytes := kcSecret.Data[kubeconfigSecretKey]
	if len(kcBytes) == 0 {
		t.Fatalf("kubeconfig Secret has no %q data", kubeconfigSecretKey)
	}
	cfg, err := clientcmd.Load(kcBytes)
	if err != nil {
		t.Fatalf("parse kubeconfig: %v", err)
	}
	if cfg.Clusters["pm-kcp"].Server != "https://kcp.pm.example/clusters/root" {
		t.Errorf("kubeconfig server mismatch")
	}
	if cfg.AuthInfos["pm-sa"].Token != "sa-token-value" {
		t.Errorf("kubeconfig SA token mismatch")
	}
}

func TestHandler_UnknownTenant_403(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := httptest.NewServer(h)
	defer srv.Close()

	// JWT signed under a different tokenID.
	body := []byte(`{"kcpURL":"x","saToken":"y"}`)
	jwt, _ := agentclient.SignCallCredential([]byte("something"), "unknown", body, 0)

	resp := doPost(t, srv, jwt, body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestHandler_VerifyFailure_WrongSecret_403(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := httptest.NewServer(h)
	defer srv.Close()

	body := []byte(`{"kcpURL":"x","saToken":"y"}`)
	jwt, _ := agentclient.SignCallCredential([]byte("wrong-secret"), ti.tokenID, body, 0)

	resp := doPost(t, srv, jwt, body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestHandshake(t *testing.T) {
	validPayload := func() []byte {
		b, _ := json.Marshal(agentclientv1.HandshakeRequest{ConnectionID: "conn-uid", KcpURL: "https://kcp/clusters/root", KcpCABundle: "ca", SAToken: "t"})
		return b
	}

	t.Run("success returns tenant and payload", func(t *testing.T) {
		ti := newTenant(t)
		h := newHandler(t, ti)
		body := validPayload()
		jwt, err := agentclient.SignCallCredential(ti.hmacSecret, ti.tokenID, body, 0)
		if err != nil {
			t.Fatal(err)
		}

		vh, err := h.doHandshake(context.Background(), jwt, body)
		if err != nil {
			t.Fatalf("handshake: %v", err)
		}
		if vh.tenant.Name != "customer" {
			t.Errorf("tenant.Name = %q, want customer", vh.tenant.Name)
		}
		if vh.payload.KcpURL != "https://kcp/clusters/root" {
			t.Errorf("payload.KcpURL = %q, want https://kcp/clusters/root", vh.payload.KcpURL)
		}
		if vh.payload.ConnectionID != "conn-uid" {
			t.Errorf("payload.ConnectionID = %q, want conn-uid", vh.payload.ConnectionID)
		}
	})

	t.Run("verify failure returns 403", func(t *testing.T) {
		ti := newTenant(t)
		h := newHandler(t, ti)
		body := validPayload()
		jwt, _ := agentclient.SignCallCredential([]byte("wrong-secret"), ti.tokenID, body, 0)

		_, err := h.doHandshake(context.Background(), jwt, body)
		var he *httpError
		if !errors.As(err, &he) {
			t.Fatalf("err = %v, want *httpError", err)
		}
		if he.code != http.StatusForbidden {
			t.Errorf("code = %d, want 403", he.code)
		}
	})

	t.Run("invalid body returns 403", func(t *testing.T) {
		ti := newTenant(t)
		h := newHandler(t, ti)
		body := []byte(`{"kcpURL":"","saToken":""}`)
		jwt, _ := agentclient.SignCallCredential(ti.hmacSecret, ti.tokenID, body, 0)

		_, err := h.doHandshake(context.Background(), jwt, body)
		var he *httpError
		if !errors.As(err, &he) {
			t.Fatalf("err = %v, want *httpError", err)
		}
		if he.code != http.StatusForbidden {
			t.Errorf("code = %d, want 403", he.code)
		}
	})

	t.Run("missing connectionID returns 403", func(t *testing.T) {
		ti := newTenant(t)
		h := newHandler(t, ti)
		body, _ := json.Marshal(agentclientv1.HandshakeRequest{KcpURL: "https://kcp/clusters/root", KcpCABundle: "ca", SAToken: "t"})
		jwt, _ := agentclient.SignCallCredential(ti.hmacSecret, ti.tokenID, body, 0)

		_, err := h.doHandshake(context.Background(), jwt, body)
		var he *httpError
		if !errors.As(err, &he) {
			t.Fatalf("err = %v, want *httpError", err)
		}
		if he.code != http.StatusForbidden {
			t.Errorf("code = %d, want 403", he.code)
		}
	})
}

// TestCommit_IdempotentPerConnectionID covers retries and re-handshakes:
// commits with the same connectionID reuse one TenantConnection (and
// reactivate it if Revoked), while a different connectionID under the
// same Tenant gets its own.
func TestCommit_IdempotentPerConnectionID(t *testing.T) {
	ctx := context.Background()
	ti := newTenant(t)
	h := newHandler(t, ti)
	commit := func(connectionID, saToken string) {
		t.Helper()
		vh := &validatedHandshake{
			tenant:  ti.tenant,
			payload: &agentclientv1.HandshakeRequest{ConnectionID: connectionID, KcpURL: "https://kcp/clusters/root", KcpCABundle: "ca", SAToken: saToken},
		}
		if err := h.doCommit(ctx, vh); err != nil {
			t.Fatalf("commit %s: %v", connectionID, err)
		}
	}
	listTenantConns := func() []remotev1alpha1.TenantConnection {
		t.Helper()
		var list remotev1alpha1.TenantConnectionList
		if err := h.Client.List(ctx, &list); err != nil {
			t.Fatalf("list TenantConnection: %v", err)
		}
		return list.Items
	}

	commit("conn-a", "token-1")
	first := listTenantConns()
	if len(first) != 1 {
		t.Fatalf("after first commit: %d TenantConnections, want 1", len(first))
	}

	// Simulate the renewal controller giving up on this TenantConnection.
	revoked := first[0].DeepCopy()
	revoked.Status.Phase = remotev1alpha1.TenantConnectionPhaseRevoked
	if err := h.Client.Status().Update(ctx, revoked); err != nil {
		t.Fatalf("mark Revoked: %v", err)
	}

	// Re-handshake for the same Connection with a fresh SA token.
	commit("conn-a", "token-2")
	again := listTenantConns()
	if len(again) != 1 {
		t.Fatalf("after re-handshake: %d TenantConnections, want 1", len(again))
	}
	if again[0].Name != first[0].Name {
		t.Errorf("TenantConnection name = %q, want %q", again[0].Name, first[0].Name)
	}
	if again[0].Status.Phase != remotev1alpha1.TenantConnectionPhaseActive {
		t.Errorf("phase = %q, want Active", again[0].Status.Phase)
	}
	kcSecret := &corev1.Secret{}
	if err := h.Client.Get(ctx, types.NamespacedName{Name: again[0].Spec.KubeconfigSecretRef.Name, Namespace: "default"}, kcSecret); err != nil {
		t.Fatalf("get kubeconfig Secret: %v", err)
	}
	cfg, err := clientcmd.Load(kcSecret.Data[kubeconfigSecretKey])
	if err != nil {
		t.Fatalf("parse kubeconfig: %v", err)
	}
	if cfg.AuthInfos["pm-sa"].Token != "token-2" {
		t.Errorf("kubeconfig token = %q, want token-2", cfg.AuthInfos["pm-sa"].Token)
	}

	// A second Connection under the same Tenant gets its own TenantConnection.
	commit("conn-b", "token-b")
	if n := len(listTenantConns()); n != 2 {
		t.Errorf("after second Connection: %d TenantConnections, want 2", n)
	}
}

func TestCommit(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	vh := &validatedHandshake{
		tenant:  ti.tenant,
		payload: &agentclientv1.HandshakeRequest{ConnectionID: "conn-uid", KcpURL: "https://kcp/clusters/root", KcpCABundle: "ca", SAToken: "t"},
	}

	if err := h.doCommit(context.Background(), vh); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var list remotev1alpha1.TenantConnectionList
	if err := h.Client.List(context.Background(), &list); err != nil {
		t.Fatalf("list TenantConnection: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 TenantConnection, got %d", len(list.Items))
	}
	if list.Items[0].Status.Phase != remotev1alpha1.TenantConnectionPhaseActive {
		t.Errorf("phase = %q, want Active", list.Items[0].Status.Phase)
	}
}

func TestHandler_Replay_403(t *testing.T) {
	ti := newTenant(t)
	h := newHandler(t, ti)
	srv := httptest.NewServer(h)
	defer srv.Close()

	payload := agentclientv1.HandshakeRequest{ConnectionID: "conn-uid", KcpURL: "https://kcp/clusters/root", KcpCABundle: "ca", SAToken: "t"}
	body, _ := json.Marshal(payload)
	jwt, _ := agentclient.SignCallCredential(ti.hmacSecret, ti.tokenID, body, 0)

	resp1 := doPost(t, srv, jwt, body)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("first dial = %d, want 200", resp1.StatusCode)
	}

	resp2 := doPost(t, srv, jwt, body)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("replay dial = %d, want 403", resp2.StatusCode)
	}
}
