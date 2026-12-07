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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// newHandshakeReconciler builds an h with stub dependencies: a fixed
// kcp external URL, a static CA bundle, and a recording invalidate
// callback whose last argument is exposed via *invalidated.
func newHandshakeReconciler(invalidated *string) *handshakeReconciler {
	return &handshakeReconciler{
		kcpExternalURL: "https://kcp.pm.example",
		readCABundle:   func() ([]byte, error) { return []byte("stub-ca-bundle"), nil },
		invalidateVer: func(u string) {
			if invalidated != nil {
				*invalidated = u
			}
		},
	}
}

func TestHandshake_200_MarksKubeconfigDelivered(t *testing.T) {
	var gotBody agentclientv1.HandshakeRequest
	var gotAuth, gotMethod, gotPath, gotRequestID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotRequestID = r.Header.Get(agentclientv1.RequestIDHeader)
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fx := newFixture(t, srv.URL)
	h := newHandshakeReconciler(nil)

	res, err := h.reconcile(testCtx(t), srv.Client(), fx.conn, "test-cluster", agentclient.V1, fx.token, "stub-sa-token")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if res.RequeueAfter != resyncInterval {
		t.Errorf("RequeueAfter = %v, want resyncInterval %v", res.RequeueAfter, resyncInterval)
	}

	cond := apimeta.FindStatusCondition(fx.conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
	if cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != pmprovidersv1alpha1.ConnectionHandshakeSucceededReason {
		t.Errorf("KubeconfigDelivered condition = %+v, want True/HandshakeSucceeded", cond)
	}
	if gotMethod != http.MethodPut {
		t.Errorf("method = %q, want PUT", gotMethod)
	}
	if want := agentclient.ConnectionPath(agentclient.V1, string(fx.conn.UID)); gotPath != want {
		t.Errorf("path = %q, want %q", gotPath, want)
	}
	if gotRequestID == "" {
		t.Errorf("%s header is empty", agentclientv1.RequestIDHeader)
	}
	if len(gotAuth) < len("Bearer ") || gotAuth[:7] != "Bearer " {
		t.Errorf("Authorization header = %q, want Bearer <jwt>", gotAuth)
	}
	if gotBody.KcpURL != "https://kcp.pm.example/clusters/test-cluster" {
		t.Errorf("kcpURL = %q, want https://kcp.pm.example/clusters/test-cluster", gotBody.KcpURL)
	}
	if gotBody.SAToken != "stub-sa-token" {
		t.Errorf("saToken = %q, want stub-sa-token", gotBody.SAToken)
	}
	if gotBody.KcpCABundle != "stub-ca-bundle" {
		t.Errorf("kcpCABundle = %q, want stub-ca-bundle", gotBody.KcpCABundle)
	}
}

func TestHandshake_Rejected_MapsReason(t *testing.T) {
	tests := []struct {
		serverReason string
		code         int
		wantReason   string
		wantRetry    time.Duration
	}{
		{agentclientv1.ReasonUnknownToken, http.StatusForbidden, pmprovidersv1alpha1.ConnectionRegistrationTokenRejectedReason, retryRejected},
		{agentclientv1.ReasonInvalidCredential, http.StatusForbidden, pmprovidersv1alpha1.ConnectionRegistrationTokenRejectedReason, retryRejected},
		{agentclientv1.ReasonCredentialExpired, http.StatusForbidden, pmprovidersv1alpha1.ConnectionHandshakeRejectedReason, retryOther},
		{agentclientv1.ReasonInternalError, http.StatusInternalServerError, pmprovidersv1alpha1.ConnectionHandshakeRejectedReason, retryOther},
	}
	for _, tc := range tests {
		t.Run(tc.serverReason, func(t *testing.T) {
			var gotRequestID string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotRequestID = r.Header.Get(agentclientv1.RequestIDHeader)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_ = json.NewEncoder(w).Encode(agentclientv1.ErrorResponse{Reason: tc.serverReason, Message: "server says why", RequestID: gotRequestID})
			}))
			defer srv.Close()

			fx := newFixture(t, srv.URL)
			var invalidated string
			h := newHandshakeReconciler(&invalidated)

			res, err := h.reconcile(testCtx(t), srv.Client(), fx.conn, "test-cluster", agentclient.V1, fx.token, "stub-sa-token")
			if err != nil {
				t.Fatalf("reconcile: %v", err)
			}
			if res.RequeueAfter != tc.wantRetry {
				t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, tc.wantRetry)
			}
			if invalidated != "" {
				t.Errorf("version cache invalidated for an answer from the agent server")
			}
			cond := apimeta.FindStatusCondition(fx.conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
			if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != tc.wantReason {
				t.Fatalf("KubeconfigDelivered condition = %+v, want False/%s", cond, tc.wantReason)
			}
			for _, want := range []string{tc.serverReason, "server says why", gotRequestID} {
				if !strings.Contains(cond.Message, want) {
					t.Errorf("message %q does not contain %q", cond.Message, want)
				}
			}
		})
	}
}

func TestHandshake_DialFailure_InvalidatesCache(t *testing.T) {
	// Close the server immediately so the PUT fails to dial.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	url := srv.URL
	srv.Close()

	fx := newFixture(t, url)
	var invalidated string
	h := newHandshakeReconciler(&invalidated)

	res, err := h.reconcile(testCtx(t), http.DefaultClient, fx.conn, "test-cluster", agentclient.V1, fx.token, "stub-sa-token")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if res.RequeueAfter != retryUnreachable {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, retryUnreachable)
	}
	if invalidated != url {
		t.Errorf("invalidateVer called with %q, want %q", invalidated, url)
	}
	cond := apimeta.FindStatusCondition(fx.conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
	if cond == nil || cond.Reason != pmprovidersv1alpha1.ConnectionServerUnreachableReason {
		t.Errorf("KubeconfigDelivered condition = %+v, want ServerUnreachable", cond)
	}
}

func TestHandshake_NonAgentResponse_UnreachableReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()

	fx := newFixture(t, srv.URL)
	var invalidated string
	h := newHandshakeReconciler(&invalidated)

	res, err := h.reconcile(testCtx(t), srv.Client(), fx.conn, "test-cluster", agentclient.V1, fx.token, "stub-sa-token")
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if res.RequeueAfter != retryUnreachable {
		t.Errorf("RequeueAfter = %v, want %v", res.RequeueAfter, retryUnreachable)
	}
	if invalidated != srv.URL {
		t.Errorf("invalidateVer called with %q, want %q", invalidated, srv.URL)
	}
	cond := apimeta.FindStatusCondition(fx.conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
	if cond == nil || cond.Reason != pmprovidersv1alpha1.ConnectionServerUnreachableReason {
		t.Errorf("KubeconfigDelivered condition = %+v, want ServerUnreachable", cond)
	}
	if cond != nil && !strings.Contains(cond.Message, "without a remote providers agent response") {
		t.Errorf("message %q should say the answer did not come from the agent server", cond.Message)
	}
}
