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

// Package oidc logs a user in to an OpenID Connect issuer with the password
// grant, without a browser: what a test needs from an identity provider
// that, like Dex with its local password connector, issues tokens for a
// username and a password.
package oidc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// A Client is a client of the issuer, as AccountInfo.spec.oidc names it.
type Client struct {
	// Issuer is the URL of the issuer; its discovery document is under
	// /.well-known/openid-configuration.
	Issuer string
	// ID and Secret are the OIDC client; Secret is empty for a public one.
	ID, Secret string
	// Scopes are requested besides openid.
	Scopes []string
}

// Tokens are the tokens of a login.
type Tokens struct {
	IDToken     string `json:"id_token"`
	AccessToken string `json:"access_token"`
}

// PasswordLogin logs the user in with the password grant and returns their
// tokens. httpClient has to trust the certificate of the issuer.
func PasswordLogin(ctx context.Context, httpClient *http.Client, client Client, username, password string) (*Tokens, error) {
	fail := func(format string, args ...any) (*Tokens, error) {
		return nil, fmt.Errorf("logging in to %s as %s: %s", client.Issuer, username, fmt.Sprintf(format, args...))
	}

	var discovery struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	if err := getJSON(ctx, httpClient, strings.TrimSuffix(client.Issuer, "/")+"/.well-known/openid-configuration", &discovery); err != nil {
		return fail("discovery: %v", err)
	}
	if discovery.TokenEndpoint == "" {
		return fail("the discovery document names no token endpoint")
	}

	form := url.Values{
		"grant_type": {"password"},
		"username":   {username},
		"password":   {password},
		"client_id":  {client.ID},
		"scope":      {strings.Join(append([]string{"openid"}, client.Scopes...), " ")},
	}
	if client.Secret != "" {
		form.Set("client_secret", client.Secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, discovery.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := httpClient.Do(req)
	if err != nil {
		return fail("%v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fail("reading the answer: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fail("%s: %s", resp.Status, body)
	}
	tokens := &Tokens{}
	if err := json.Unmarshal(body, tokens); err != nil {
		return fail("decoding the tokens: %v", err)
	}
	if tokens.IDToken == "" {
		return fail("the answer has no ID token")
	}
	return tokens, nil
}

func getJSON(ctx context.Context, httpClient *http.Client, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
