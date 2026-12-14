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

// Package dex logs users in to a Dex that issues the tokens of a Platform
// Mesh whose organizations share one issuer (spec.authentication.oidc), like
// the Tilt environment started with --with=dex.
//
//	d := pm.Dex(t)
//	token, err := d.Login(ctx, "dev@portal.localhost", "password")
//	cl := tenant.Client(t, tenant.WithToken(kcp, token), tenant.OrganizationPath("alpha"))
package dex

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultScopes are what a login requests unless told otherwise: the e-mail
// kcp names the user by, and the groups that say which organizations the
// user belongs to. Dex adds neither to a token without its scope.
var DefaultScopes = []string{"openid", "email", "groups"}

// Client logs in to one Dex through one of its OIDC clients.
type Client struct {
	issuer       string
	clientID     string
	clientSecret string
	http         *http.Client
}

// New returns a Client of the Dex at issuer, for its OIDC client clientID
// with clientSecret. The certificate of Dex is checked against roots, or the
// system's when roots is nil.
func New(issuer, clientID, clientSecret string, roots *x509.CertPool) Client {
	return Client{
		issuer:       strings.TrimSuffix(issuer, "/"),
		clientID:     clientID,
		clientSecret: clientSecret,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		},
	}
}

// Login logs the static user with the email in with the password and returns
// their ID token, which is what kcp takes. It is the password grant: Dex
// allows it with a password connector, and it needs no browser. scopes
// default to DefaultScopes; a login without "groups" gets a token that names
// no organization.
func (c Client) Login(ctx context.Context, email, password string, scopes ...string) (string, error) {
	if len(scopes) == 0 {
		scopes = DefaultScopes
	}
	form := url.Values{
		"grant_type": {"password"},
		"username":   {email},
		"password":   {password},
		"scope":      {strings.Join(scopes, " ")},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.issuer+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(c.clientID), url.QueryEscape(c.clientSecret))

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("logging in to %s as %s: %w", c.issuer, email, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("logging in to %s as %s: %w", c.issuer, email, err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("logging in to %s as %s: %s: %s", c.issuer, email, resp.Status, strings.TrimSpace(string(body)))
	}
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tokens); err != nil {
		return "", fmt.Errorf("logging in to %s as %s: %w", c.issuer, email, err)
	}
	if tokens.IDToken == "" {
		return "", fmt.Errorf("logging in to %s as %s: the answer has no id_token", c.issuer, email)
	}
	return tokens.IDToken, nil
}
