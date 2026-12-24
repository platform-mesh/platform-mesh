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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
)

// Error is returned by PutConnection and DeleteConnection when the
// remote providers agent server rejected the request. Callers act on
// Reason.
type Error struct {
	StatusCode int
	ErrorResponse
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s (HTTP %d, request-id %s)", e.Reason, e.Message, e.StatusCode, e.RequestID)
}

// UnexpectedResponseError is returned when a non-200 response does not
// carry an ErrorResponse, i.e. it did not come from the remote providers
// agent server (e.g. an ingress error page, or a wrong URL).
type UnexpectedResponseError struct {
	StatusCode int
	// Body is the start of the response body, for diagnostics.
	Body string
}

func (e *UnexpectedResponseError) Error() string {
	return fmt.Sprintf("HTTP %d without a remote providers agent response: %s", e.StatusCode, e.Body)
}

// PutConnection delivers the kubeconfig for connectionID to
// the remote providers agent server at baseURL, signing the request
// with the registration token. connectionID must be URL-path-safe (PM
// uses Connection UIDs). requestID is sent as RequestIDHeader.
//
// It returns nil on success, *Error if the server rejected the request,
// *UnexpectedResponseError if something else answered, and the
// transport error otherwise.
func PutConnection(ctx context.Context, httpClient *http.Client, baseURL, connectionID string, token agentclient.Token, body HandshakeRequest, requestID string) error {
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal request body: %w", err)
	}
	return do(ctx, httpClient, http.MethodPut, baseURL, connectionID, token, bodyBytes, requestID)
}

// DeleteConnection removes what PutConnection delivered for
// connectionID. Deleting a connection the server does not have
// succeeds. Errors are as for PutConnection.
func DeleteConnection(ctx context.Context, httpClient *http.Client, baseURL, connectionID string, token agentclient.Token, requestID string) error {
	return do(ctx, httpClient, http.MethodDelete, baseURL, connectionID, token, nil, requestID)
}

func do(ctx context.Context, httpClient *http.Client, method, baseURL, connectionID string, token agentclient.Token, body []byte, requestID string) error {
	path := agentclient.ConnectionPath(agentclient.V1, connectionID)
	jwt, err := agentclient.SignCallCredential(token.Secret, token.TokenID, method, path, body)
	if err != nil {
		return fmt.Errorf("sign call credential: %w", err)
	}
	// The base URL may carry a prefix the server is mounted under.
	target, err := url.JoinPath(baseURL, path)
	if err != nil {
		return fmt.Errorf("build request URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if requestID != "" {
		req.Header.Set(RequestIDHeader, requestID)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode == http.StatusOK {
		return nil
	}

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType == "application/json" {
		var er ErrorResponse
		if json.Unmarshal(raw, &er) == nil && er.Reason != "" {
			return &Error{StatusCode: resp.StatusCode, ErrorResponse: er}
		}
	}
	snippet := strings.TrimSpace(string(raw))
	if len(snippet) > 200 {
		snippet = snippet[:200] + "…"
	}
	return &UnexpectedResponseError{StatusCode: resp.StatusCode, Body: snippet}
}
