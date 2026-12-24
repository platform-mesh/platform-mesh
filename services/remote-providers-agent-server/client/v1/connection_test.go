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

package v1

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
)

var testToken = agentclient.Token{TokenID: "id", Secret: []byte("secret")}

func TestPutConnection_SignsRequestUnderBasePrefix(t *testing.T) {
	var gotPath, gotRequestID string
	var verifyErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotRequestID = r.Header.Get(RequestIDHeader)
		body, _ := io.ReadAll(r.Body)
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Signed for the protocol path, not the prefixed one.
		_, verifyErr = agentclient.Verify(testToken.Secret, jwt, r.Method, agentclient.ConnectionPath(agentclient.V1, "uid-1"), body, 0)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	err := PutConnection(context.Background(), srv.Client(), srv.URL+"/prefix/", "uid-1", testToken,
		HandshakeRequest{KcpURL: "https://kcp/clusters/x", SAToken: "t"}, "rid-1")
	if err != nil {
		t.Fatalf("PutConnection: %v", err)
	}
	if gotPath != "/prefix/v1/connections/uid-1" {
		t.Errorf("path = %q, want /prefix/v1/connections/uid-1", gotPath)
	}
	if gotRequestID != "rid-1" {
		t.Errorf("request ID = %q, want rid-1", gotRequestID)
	}
	if verifyErr != nil {
		t.Errorf("server-side Verify: %v", verifyErr)
	}
}

func TestDeleteConnection_Errors(t *testing.T) {
	t.Run("agent error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(ErrorResponse{Reason: ReasonUnknownToken, Message: "m", RequestID: "rid"})
		}))
		defer srv.Close()

		err := DeleteConnection(context.Background(), srv.Client(), srv.URL, "uid-1", testToken, "rid")
		var agentErr *Error
		if !errors.As(err, &agentErr) {
			t.Fatalf("err = %v, want *Error", err)
		}
		if agentErr.Reason != ReasonUnknownToken || agentErr.StatusCode != http.StatusForbidden || agentErr.RequestID != "rid" {
			t.Errorf("Error = %+v", agentErr)
		}
	})

	t.Run("not from the agent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html>502 Bad Gateway</html>")
		}))
		defer srv.Close()

		err := DeleteConnection(context.Background(), srv.Client(), srv.URL, "uid-1", testToken, "rid")
		var unexpected *UnexpectedResponseError
		if !errors.As(err, &unexpected) {
			t.Fatalf("err = %v, want *UnexpectedResponseError", err)
		}
		if unexpected.StatusCode != http.StatusBadGateway || !strings.Contains(unexpected.Body, "502 Bad Gateway") {
			t.Errorf("UnexpectedResponseError = %+v", unexpected)
		}
	})
}
