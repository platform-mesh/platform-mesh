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

package endpoint

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	pmgatewayv1alpha1 "go.platform-mesh.io/apis/gateway/v1alpha1"
)

func TestUsesServiceAccountForRequests(t *testing.T) {
	tests := []struct {
		name           string
		metadata       *pmgatewayv1alpha1.ClusterMetadata
		want           bool
		wantErrMessage string
	}{
		{
			name:     "missing metadata uses caller token",
			metadata: nil,
		},
		{
			name:     "omitted mode uses caller token",
			metadata: &pmgatewayv1alpha1.ClusterMetadata{},
		},
		{
			name: "explicit user token mode uses caller token",
			metadata: &pmgatewayv1alpha1.ClusterMetadata{
				RequestIdentityMode: pmgatewayv1alpha1.RequestIdentityModeUserToken,
			},
		},
		{
			name: "service account mode uses service account",
			metadata: &pmgatewayv1alpha1.ClusterMetadata{
				RequestIdentityMode: pmgatewayv1alpha1.RequestIdentityModeServiceAccount,
			},
			want: true,
		},
		{
			name: "unknown mode fails closed",
			metadata: &pmgatewayv1alpha1.ClusterMetadata{
				RequestIdentityMode: pmgatewayv1alpha1.RequestIdentityMode("unknown"),
			},
			wantErrMessage: `unsupported request identity mode "unknown"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := usesServiceAccountForRequests(tt.metadata)
			if tt.wantErrMessage != "" {
				require.EqualError(t, err, tt.wantErrMessage)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestIsPlaygroundPageRequest(t *testing.T) {
	const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

	tests := []struct {
		name   string
		method string
		target string
		accept string
		body   string
		want   bool
	}{
		{name: "browser opens playground", method: http.MethodGet, target: "/graphql", accept: browserAccept, want: true},
		{name: "GET with query parameter", method: http.MethodGet, target: "/graphql?query=%7B__typename%7D", accept: browserAccept, want: false},
		{name: "GET with empty query parameter", method: http.MethodGet, target: "/graphql?query=", accept: browserAccept, want: false},
		{name: "GET with raw parameter", method: http.MethodGet, target: "/graphql?raw", accept: browserAccept, want: false},
		{name: "GET asking for JSON", method: http.MethodGet, target: "/graphql", accept: "application/json", want: false},
		{name: "GET accepting both HTML and JSON", method: http.MethodGet, target: "/graphql", accept: "text/html, application/json", want: false},
		{name: "GET without Accept", method: http.MethodGet, target: "/graphql", want: false},
		{name: "SSE GET", method: http.MethodGet, target: "/graphql", accept: "text/event-stream", body: `{"query":"subscription { x }"}`, want: false},
		{name: "mutation via GET", method: http.MethodGet, target: "/graphql?query=mutation%7B__typename%7D", accept: "*/*", want: false},
		{name: "POST from browser", method: http.MethodPost, target: "/graphql", accept: browserAccept, body: `{"query":"{__typename}"}`, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}
			require.Equal(t, tt.want, isPlaygroundPageRequest(req))
		})
	}
}
