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
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// CallCredentialTTL is the lifetime of every call credential.
// SignCallCredential always uses it, and Verify rejects a credential
// whose exp lies further ahead than this plus the skew.
const CallCredentialTTL = 60 * time.Second

// DefaultCallCredentialSkew is the default clock-skew tolerance for the exp
// and iat checks.
const DefaultCallCredentialSkew = 30 * time.Second

// Sentinel errors returned by Verify / ParseUnverified. The remote
// providers agent server answers ErrCredExpired with CredentialExpired and
// all others with InvalidCredential.
var (
	ErrBadAlgorithm    = errors.New("connect: call credential uses non-HS256 algorithm")
	ErrInvalidCred     = errors.New("connect: invalid call credential")
	ErrCredExpired     = errors.New("connect: call credential expired")
	ErrBodyMismatch    = errors.New("connect: call credential body hash mismatch")
	ErrRequestMismatch = errors.New("connect: call credential method or path mismatch")
	ErrMissingTokenID  = errors.New("connect: call credential has no sub claim")
)

// CallClaims is the JWT claim set used for per-call credentials. sub
// carries the Tenant's tokenID; method, path and body_sha256 bind the
// credential to one request, so a credential signed for a PUT of one
// connection cannot be used to DELETE it or to act on another one.
type CallClaims struct {
	jwt.RegisteredClaims
	// Method is the HTTP method of the request.
	Method string `json:"method"`
	// Path is the protocol path of the request, without any deployment
	// prefix the server is mounted under, e.g. ConnectionPath(V1, id).
	Path       string `json:"path"`
	BodySHA256 string `json:"body_sha256"`
}

// SignCallCredential mints a short-lived JWT HS256 call credential, valid
// for CallCredentialTTL. tokenID is written to sub,
// method and path to their claims, and the body hash to body_sha256.
func SignCallCredential(secret []byte, tokenID, method, path string, body []byte) (string, error) {
	if tokenID == "" {
		return "", ErrMissingTokenID
	}

	now := time.Now()
	claims := CallClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   tokenID,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(CallCredentialTTL)),
		},
		Method:     method,
		Path:       path,
		BodySHA256: bodyHash(body),
	}

	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return tok.SignedString(secret)
}

// ParseUnverified decodes the JWT without verifying its signature and
// returns the claims. The remote providers agent server needs sub
// (tokenID) to resolve which Tenant's HMAC secret to verify against; call Verify
// afterwards with the resolved secret.
func ParseUnverified(token string) (CallClaims, error) {
	parser := jwt.NewParser()
	var claims CallClaims
	parsed, _, err := parser.ParseUnverified(token, &claims)
	if err != nil {
		return CallClaims{}, fmt.Errorf("%w: %v", ErrInvalidCred, err)
	}
	if parsed.Method == nil || parsed.Method.Alg() != jwt.SigningMethodHS256.Alg() {
		return CallClaims{}, ErrBadAlgorithm
	}
	if claims.Subject == "" {
		return CallClaims{}, ErrMissingTokenID
	}
	return claims, nil
}

// Verify validates a call credential against the given HMAC secret and
// request (method, protocol path, body). It enforces HS256, checks
// signature and exp/iat with the configured clock-skew tolerance,
// compares method and path, and recomputes the body hash.
// On success returns the parsed claims.
//
// Pass skew <= 0 to use DefaultCallCredentialSkew.
func Verify(secret []byte, token, method, path string, body []byte, skew time.Duration) (CallClaims, error) {
	if skew <= 0 {
		skew = DefaultCallCredentialSkew
	}

	var claims CallClaims
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithLeeway(skew),
		jwt.WithExpirationRequired(),
	)
	parsed, err := parser.ParseWithClaims(token, &claims, func(_ *jwt.Token) (any, error) {
		return secret, nil
	})
	if err != nil {
		switch {
		case errors.Is(err, jwt.ErrTokenExpired), errors.Is(err, jwt.ErrTokenNotValidYet):
			return CallClaims{}, ErrCredExpired
		default:
			return CallClaims{}, fmt.Errorf("%w: %v", ErrInvalidCred, err)
		}
	}
	if !parsed.Valid {
		return CallClaims{}, ErrInvalidCred
	}
	if claims.Subject == "" {
		return CallClaims{}, ErrMissingTokenID
	}
	if claims.ExpiresAt.After(time.Now().Add(CallCredentialTTL + skew)) {
		return CallClaims{}, fmt.Errorf("%w: exp is more than %s ahead", ErrInvalidCred, CallCredentialTTL+skew)
	}
	if claims.Method != method || claims.Path != path {
		return CallClaims{}, ErrRequestMismatch
	}
	if claims.BodySHA256 != bodyHash(body) {
		return CallClaims{}, ErrBodyMismatch
	}
	return claims, nil
}

func bodyHash(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
