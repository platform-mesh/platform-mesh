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

package scim

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/iam-service/pkg/config"
	"go.platform-mesh.io/iam-service/pkg/graph"
)

func testSCIMConfig(baseURL string) *config.ServiceConfig {
	cfg := config.NewServiceConfig()
	cfg.IDM.Provider = "scim"
	cfg.JWT.UserIDClaim = "email"
	cfg.SCIM.BaseURL = baseURL
	cfg.SCIM.PageSize = 2
	cfg.SCIM.Cache.Enabled = false
	return cfg
}

func TestNew_Validation(t *testing.T) {
	_, err := New(nil)
	require.Error(t, err)

	cfg := testSCIMConfig("ftp://scim.example")
	_, err = New(cfg)
	require.ErrorContains(t, err, "http or https")

	cfg = testSCIMConfig("https://scim.example")
	cfg.SCIM.EmailFilterTemplate = "emails.value eq fixed"
	_, err = New(cfg)
	require.ErrorContains(t, err, "%s")

	cfg = testSCIMConfig("https://scim.example")
	cfg.SCIM.CAFile = "/does/not/exist/ca.crt"
	_, err = New(cfg)
	require.Error(t, err)

	badCA := filepath.Join(t.TempDir(), "bad.crt")
	require.NoError(t, os.WriteFile(badCA, []byte("not-a-cert"), 0o600))
	cfg.SCIM.CAFile = badCA
	_, err = New(cfg)
	require.ErrorContains(t, err, "no valid certificates")
}

func TestNew_WithTLSServerAndTokenFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer file-secret", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(listResponse{
			TotalResults: 1,
			Resources: []resource{{
				ID:   "scim-1",
				Name: &scimName{GivenName: "Alice", FamilyName: "Smith"},
				Emails: []multiVal{
					{Value: "alice@example.com", Primary: true},
				},
			}},
		})
	}))
	defer srv.Close()

	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NoError(t, os.WriteFile(caFile, caPEM, 0o600))

	tokenFile := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("file-secret\n"), 0o600))

	cfg := testSCIMConfig(srv.URL)
	cfg.SCIM.CAFile = caFile
	cfg.SCIM.BearerTokenFile = tokenFile
	cfg.SCIM.Cache.Enabled = true

	d, err := New(cfg)
	require.NoError(t, err)
	assert.False(t, d.SupportsInvites())

	user, err := d.UserByMail(t.Context(), "alice@example.com")
	require.NoError(t, err)
	require.NotNil(t, user)
	assert.Equal(t, "scim-1", user.UserID)
	assert.Equal(t, "alice@example.com", user.Email)
	require.NotNil(t, user.FirstName)
	assert.Equal(t, "Alice", *user.FirstName)
	require.NotNil(t, user.LastName)
	assert.Equal(t, "Smith", *user.LastName)

	// Cached lookup returns copy without hitting server again.
	srv.Close()
	cached, err := d.UserByMail(t.Context(), "ALICE@example.com")
	require.NoError(t, err)
	assert.Equal(t, "Alice", *cached.FirstName)
}

func TestUserByMail_Scenarios(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, "Bearer static-secret", r.Header.Get("Authorization"))
		filter := r.URL.Query().Get("filter")
		w.Header().Set("Content-Type", "application/json")

		switch filter {
		case `emails.value eq "fallback@example.com"`:
			w.WriteHeader(http.StatusBadRequest)
		case `userName eq "fallback@example.com"`:
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 1,
				Resources:    []resource{{ID: "u-fb", UserName: "fallback@example.com"}},
			})
		case `emails.value eq "missing@example.com"`:
			_ = json.NewEncoder(w).Encode(listResponse{})
		case `emails.value eq "notfound@example.com"`:
			w.WriteHeader(http.StatusNotFound)
		case `emails.value eq "dup@example.com"`:
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 2,
				Resources: []resource{
					{ID: "u-1", Emails: []multiVal{{Value: "dup@example.com"}}},
					{ID: "u-2", Emails: []multiVal{{Value: "dup@example.com"}}},
				},
			})
		case `emails.value eq "err@example.com"`:
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 1,
				Resources: []resource{{
					ID:     "u-alice",
					Emails: []multiVal{{Value: "secondary@example.com"}, {Value: "alice@example.com", Primary: true}},
					Name:   &scimName{GivenName: "Alice", FamilyName: "Doe"},
				}},
			})
		}
	}))
	defer srv.Close()

	cfg := testSCIMConfig(srv.URL)
	cfg.SCIM.BearerToken = "static-secret"
	cfg.JWT.UsernamePrefix = "oidc:"
	d, err := New(cfg)
	require.NoError(t, err)

	// Empty email returns nil.
	u, err := d.UserByMail(t.Context(), "oidc: ")
	require.NoError(t, err)
	assert.Nil(t, u)

	// Prefixed email strips prefix and resolves user.
	u, err = d.UserByMail(t.Context(), "oidc:alice@example.com")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "alice@example.com", u.Email)

	// 400 on emails.value falls back to userName eq.
	u, err = d.UserByMail(t.Context(), "fallback@example.com")
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "u-fb", u.UserID)

	// Empty and 404 return nil, nil.
	u, err = d.UserByMail(t.Context(), "missing@example.com")
	require.NoError(t, err)
	assert.Nil(t, u)

	u, err = d.UserByMail(t.Context(), "notfound@example.com")
	require.NoError(t, err)
	assert.Nil(t, u)

	// Duplicate matches fail explicitly.
	_, err = d.UserByMail(t.Context(), "dup@example.com")
	require.ErrorContains(t, err, "expected 1 user")

	// Server error fails explicitly.
	_, err = d.UserByMail(t.Context(), "err@example.com")
	require.ErrorContains(t, err, "status 500")
}

func TestGetUsers_PaginationAndInactive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startIndex := r.URL.Query().Get("startIndex")
		w.Header().Set("Content-Type", "application/json")

		inactive := false
		active := true
		switch startIndex {
		case "1":
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 3,
				StartIndex:   1,
				ItemsPerPage: 2,
				Resources: []resource{
					{ID: "1", Active: &active, Emails: []multiVal{{Value: "alice@example.com"}}, Name: &scimName{GivenName: "Alice", FamilyName: "A"}},
					{ID: "2", Active: &inactive, Emails: []multiVal{{Value: "disabled@example.com"}}},
				},
			})
		case "3":
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 3,
				StartIndex:   3,
				ItemsPerPage: 1,
				Resources: []resource{
					{ID: "3", UserName: "bob@example.com"},
					{ID: "4", UserName: "no-email-user"},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(listResponse{})
		}
	}))
	defer srv.Close()

	cfg := testSCIMConfig(srv.URL)
	cfg.SCIM.Cache.Enabled = true
	cfg.SCIM.Cache.TTL = time.Minute
	d, err := New(cfg)
	require.NoError(t, err)

	users, err := d.GetUsers(t.Context())
	require.NoError(t, err)
	require.Len(t, users, 2)
	assert.Equal(t, "alice@example.com", users[0].Email)
	assert.Equal(t, "bob@example.com", users[1].Email)
}

func TestEnrichUserRoles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/Users/sub-bob" {
			_ = json.NewEncoder(w).Encode(resource{
				ID:     "sub-bob",
				Emails: []multiVal{{Value: "bob@example.com", Primary: true}},
				Name:   &scimName{GivenName: "Bob", FamilyName: "Builder"},
			})
			return
		}
		if r.URL.Path == "/Users/unknown" || r.URL.Path == "/Users/pref-carol" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		filter := r.URL.Query().Get("filter")
		if filter == `emails.value eq "alice@example.com"` {
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 1,
				Resources: []resource{{
					ID:     "scim-alice",
					Emails: []multiVal{{Value: "alice@example.com"}},
					Name:   &scimName{GivenName: "Alice", FamilyName: "Wonder"},
				}},
			})
			return
		}
		if filter == `userName eq "pref-carol"` {
			_ = json.NewEncoder(w).Encode(listResponse{
				TotalResults: 1,
				Resources: []resource{{
					ID:       "scim-carol",
					UserName: "pref-carol",
					Emails:   []multiVal{{Value: "carol@example.com"}},
					Name:     &scimName{GivenName: "Carol", FamilyName: "King"},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(listResponse{})
	}))
	defer srv.Close()

	cfg := testSCIMConfig(srv.URL)
	cfg.JWT.UsernamePrefix = "oidc:"
	cfg.SCIM.Cache.Enabled = true
	d, err := New(cfg)
	require.NoError(t, err)

	roles := []*graph.UserRoles{
		{User: &graph.User{Email: "oidc:alice@example.com"}},
		{User: &graph.User{Email: "oidc:sub-bob"}},
		{User: &graph.User{Email: "oidc:pref-carol"}},
		{User: &graph.User{Email: "oidc:unknown@example.com"}},
		nil,
		{},
	}

	require.NoError(t, d.EnrichUserRoles(context.Background(), roles))
	assert.Equal(t, "scim-alice", roles[0].User.UserID)
	assert.Equal(t, "alice@example.com", roles[0].User.Email)
	require.NotNil(t, roles[0].User.FirstName)
	assert.Equal(t, "Alice", *roles[0].User.FirstName)

	assert.Equal(t, "sub-bob", roles[1].User.UserID)
	assert.Equal(t, "bob@example.com", roles[1].User.Email)
	assert.Equal(t, "Bob", *roles[1].User.FirstName)

	assert.Equal(t, "scim-carol", roles[2].User.UserID)
	assert.Equal(t, "carol@example.com", roles[2].User.Email)
	assert.Equal(t, "Carol", *roles[2].User.FirstName)

	assert.Equal(t, "oidc:unknown@example.com", roles[3].User.UserID)
	assert.Equal(t, "unknown@example.com", roles[3].User.Email)
}

func TestEscapeSCIMFilterValue(t *testing.T) {
	assert.Equal(t, `a\"b\\c`, escapeSCIMFilterValue(`a"b\c`))
}
