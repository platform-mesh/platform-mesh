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

package graphql

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/graphql-go/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/kubernetes-graphql-gateway/gateway/gateway/config"
)

func TestExecutedQuery(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		target      string
		contentType string
		accept      string
		body        string
		want        string
		wantErr     bool
	}{
		{name: "JSON POST", method: http.MethodPost, target: "/", contentType: "application/json", body: `{"query":"{ a }"}`, want: "{ a }"},
		{name: "URL query wins over JSON body", method: http.MethodPost, target: "/?query=" + url.QueryEscape("{ b }"), contentType: "application/json", body: `{"query":"{ a }"}`, want: "{ b }"},
		{name: "raw graphql body", method: http.MethodPost, target: "/", contentType: "application/graphql", body: "{ c }", want: "{ c }"},
		{name: "form body", method: http.MethodPost, target: "/", contentType: "application/x-www-form-urlencoded", body: url.Values{"query": {"{ d }"}}.Encode(), want: "{ d }"},
		{name: "GET URL query", method: http.MethodGet, target: "/?query=" + url.QueryEscape("{ e }"), want: "{ e }"},
		{name: "GET body is ignored by the executor", method: http.MethodGet, target: "/", body: `{"query":"{ f }"}`, want: ""},
		{name: "SSE uses JSON body only", method: http.MethodPost, target: "/?query=" + url.QueryEscape("{ g }"), accept: "text/event-stream", body: `{"query":"subscription { h }"}`, want: "subscription { h }"},
		{name: "SSE GET with JSON body", method: http.MethodGet, target: "/", accept: "text/event-stream", body: `{"query":"subscription { i }"}`, want: "subscription { i }"},
		{name: "SSE invalid JSON", method: http.MethodPost, target: "/", accept: "text/event-stream", body: `nope`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.target, strings.NewReader(tt.body))
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			if tt.accept != "" {
				req.Header.Set("Accept", tt.accept)
			}

			got, err := ExecutedQuery(req)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)

			rest, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			assert.Equal(t, tt.body, string(rest), "body must be restored for the executor")
		})
	}
}

// TestPlaygroundPageRendersWithoutQuery verifies that a browser GET without a
// query (what the endpoint lets through unauthenticated) gets the UI page and
// that the handler has no operation to execute for it.
func TestPlaygroundPageRendersWithoutQuery(t *testing.T) {
	var resolved bool
	schema, err := graphql.NewSchema(graphql.SchemaConfig{
		Query: graphql.NewObject(graphql.ObjectConfig{
			Name: "Query",
			Fields: graphql.Fields{
				"hello": &graphql.Field{
					Type: graphql.String,
					Resolve: func(graphql.ResolveParams) (any, error) {
						resolved = true
						return "world", nil
					},
				},
			},
		}),
	})
	require.NoError(t, err)

	h := NewGraphQLServer(config.GraphQL{PlaygroundEnabled: true, GraphiQL: true}).CreateHandler(&schema)

	req := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec := httptest.NewRecorder()
	h.Handler.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, strings.ToLower(rec.Body.String()), "<html")
	assert.False(t, resolved, "no resolver may run when serving the UI page")
}
