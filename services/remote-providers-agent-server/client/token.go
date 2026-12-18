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

package client

import (
	"encoding/base64"
	"errors"
	"strings"
)

// TokenPrefix starts every registration token. It names the format and its
// version.
const TokenPrefix = "pmrt1"

// ErrInvalidToken is returned by ParseToken for a malformed registration
// token.
var ErrInvalidToken = errors.New("connect: invalid registration token")

// Token is a parsed registration token, pmrt1.<tokenID>.<secret>.
type Token struct {
	// TokenID identifies the Tenant. It is not secret.
	TokenID string

	// Secret is the HMAC key that signs call credentials. Keep it secret.
	Secret []byte
}

// ParseToken parses a registration token in the pmrt1.<tokenID>.<secret>
// form.
func ParseToken(s string) (Token, error) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return Token{}, ErrInvalidToken
	}
	if parts[0] != TokenPrefix {
		return Token{}, ErrInvalidToken
	}
	if parts[1] == "" || parts[2] == "" {
		return Token{}, ErrInvalidToken
	}

	secret, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Token{}, ErrInvalidToken
	}

	return Token{
		TokenID: parts[1],
		Secret:  secret,
	}, nil
}

// String returns the token as pmrt1.<tokenID>.<secret>, with the secret
// base64url-encoded without padding.
func (t Token) String() string {
	return strings.Join([]string{
		TokenPrefix,
		t.TokenID,
		base64.RawURLEncoding.EncodeToString(t.Secret),
	}, ".")
}
