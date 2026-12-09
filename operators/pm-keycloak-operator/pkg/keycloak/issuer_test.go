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

package keycloak

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssuerURLs(t *testing.T) {
	assert.Equal(t, "https://kc.example/keycloak/realms/master", RealmIssuerURL("https://kc.example/keycloak", MasterRealm))
	assert.Equal(t, "https://portal.dev.local:8443/keycloak/realms/acme", PublicIssuerURL("portal.dev.local:8443", "acme"))
}

func TestNewAdminHTTPClient(t *testing.T) {
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	mux.HandleFunc("/realms/master/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 srv.URL + "/realms/master",
			"authorization_endpoint": srv.URL + "/realms/master/protocol/openid-connect/auth",
			"token_endpoint":         srv.URL + "/realms/master/protocol/openid-connect/token",
		}))
	})
	mux.HandleFunc("/realms/master/protocol/openid-connect/token", func(w http.ResponseWriter, r *http.Request) {
		id, secret, ok := r.BasicAuth()
		assert.True(t, ok)
		assert.Equal(t, "operator", id)
		assert.Equal(t, "s3cret", secret)
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"access_token": "admin-token", "token_type": "Bearer", "expires_in": 60,
		}))
	})
	mux.HandleFunc("/admin/realms/acme", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer admin-token", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	})

	httpClient, err := NewAdminHTTPClient(t.Context(), srv.URL, "operator", "s3cret")
	require.NoError(t, err)

	exists, err := NewAdminClient(httpClient, srv.URL, MasterRealm).RealmExists(t.Context(), "acme")
	require.NoError(t, err)
	assert.True(t, exists)
}

func TestNewAdminHTTPClient_DiscoveryFails(t *testing.T) {
	srv := closedServer(t)

	_, err := NewAdminHTTPClient(t.Context(), srv.URL, "operator", "s3cret")
	require.Error(t, err)
}
