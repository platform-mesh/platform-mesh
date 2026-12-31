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

package transformer

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/go-jose/go-jose/v4"
	gojosejwt "github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmjwt "go.platform-mesh.io/golang-commons/jwt"
	"go.platform-mesh.io/iam-service/pkg/config"
	"go.platform-mesh.io/iam-service/pkg/graph"
)

func signedTestToken(t *testing.T, claims map[string]any) pmjwt.WebToken {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	require.NoError(t, err)
	raw, err := gojosejwt.Signed(signer).Claims(claims).Serialize()
	require.NoError(t, err)
	wt, err := pmjwt.New(raw, []jose.SignatureAlgorithm{jose.RS256})
	require.NoError(t, err)
	return wt
}

func TestUserTransformer_Transform(t *testing.T) {
	t.Run("nil user or transformer", func(t *testing.T) {
		tr := NewUserTransformer(&config.JWTConfig{UserIDClaim: "email"})
		assert.Nil(t, tr.Transform(nil))

		var nilTr *UserTransformer
		u := &graph.User{UserID: "sub-1", Email: "alice@example.com"}
		assert.Same(t, u, nilTr.Transform(u))
	})

	t.Run("email claim sets UserID to Email", func(t *testing.T) {
		tr := NewUserTransformer(&config.JWTConfig{UserIDClaim: "email"})
		got := tr.Transform(&graph.User{UserID: "uuid-1", Email: "alice@example.com"})
		assert.Equal(t, "alice@example.com", got.UserID)
		assert.Equal(t, "alice@example.com", got.Email)
	})

	t.Run("dash prefix behaves as no prefix", func(t *testing.T) {
		tr := NewUserTransformer(&config.JWTConfig{UserIDClaim: "sub", UsernamePrefix: "-"})
		got := tr.Transform(&graph.User{UserID: "sub-123", Email: "alice@example.com"})
		assert.Equal(t, "sub-123", got.UserID)
		assert.Equal(t, "alice@example.com", got.Email)
	})

	t.Run("email claim with username prefix prefixes UserID and cleans Email", func(t *testing.T) {
		tr := NewUserTransformer(&config.JWTConfig{UserIDClaim: "email", UsernamePrefix: "oidc:"})
		got := tr.Transform(&graph.User{UserID: "", Email: "oidc:alice@example.com"})
		assert.Equal(t, "oidc:alice@example.com", got.UserID)
		assert.Equal(t, "alice@example.com", got.Email)
	})

	t.Run("sub claim with issuer# prefix applies prefix once", func(t *testing.T) {
		tr := NewUserTransformer(&config.JWTConfig{UserIDClaim: "sub", UsernamePrefix: "https://issuer.example#"})
		got := tr.Transform(&graph.User{UserID: "user-123", Email: "alice@example.com"})
		assert.Equal(t, "https://issuer.example#user-123", got.UserID)
		assert.Equal(t, "alice@example.com", got.Email)

		got2 := tr.Transform(&graph.User{UserID: "https://issuer.example#user-123", Email: "alice@example.com"})
		assert.Equal(t, "https://issuer.example#user-123", got2.UserID)
	})
}

func TestUserTransformer_TokenUserID(t *testing.T) {
	wt := signedTestToken(t, map[string]any{
		"sub":                "sub-123",
		"email":              "alice@example.com",
		"preferred_username": "alice",
	})

	assert.Equal(t, "sub-123", (*UserTransformer)(nil).TokenUserID(wt))
	assert.Equal(t, "alice@example.com", NewUserTransformer(&config.JWTConfig{UserIDClaim: "email"}).TokenUserID(wt))
	assert.Equal(t, "oidc:alice@example.com", NewUserTransformer(&config.JWTConfig{UserIDClaim: "email", UsernamePrefix: "oidc:"}).TokenUserID(wt))
	assert.Equal(t, "https://issuer.example#sub-123", NewUserTransformer(&config.JWTConfig{UserIDClaim: "sub", UsernamePrefix: "https://issuer.example#"}).TokenUserID(wt))
	assert.Equal(t, "sub-123", NewUserTransformer(&config.JWTConfig{UserIDClaim: "sub", UsernamePrefix: "-"}).TokenUserID(wt))
	assert.Equal(t, "oidc:alice", NewUserTransformer(&config.JWTConfig{UserIDClaim: "preferred_username", UsernamePrefix: "oidc:"}).TokenUserID(wt))
	assert.Equal(t, "", NewUserTransformer(&config.JWTConfig{UserIDClaim: "missing_claim", UsernamePrefix: "oidc:"}).TokenUserID(wt))
	assert.Equal(t, "alice@example.com", NewUserTransformer(&config.JWTConfig{UsernamePrefix: "oidc:"}).StripPrefix(" oidc:alice@example.com "))
	assert.Equal(t, "alice@example.com", (*UserTransformer)(nil).StripPrefix(" alice@example.com "))
}
