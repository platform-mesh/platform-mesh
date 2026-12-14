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
	"context"
	"fmt"
	"net/http"

	"github.com/coreos/go-oidc"
	"golang.org/x/oauth2/clientcredentials"
)

// MasterRealm is the realm Keycloak's administration API is authenticated against.
const MasterRealm = "master"

// RealmIssuerURL returns the issuer of realm below a Keycloak base URL,
// e.g. https://portal.dev.local:8443/keycloak.
func RealmIssuerURL(baseURL, realm string) string {
	return fmt.Sprintf("%s/realms/%s", baseURL, realm)
}

// PublicIssuerURL returns the issuer tokens of realm carry in a Platform Mesh
// installation: Keycloak is exposed below /keycloak on the base domain.
// baseDomain may include a port.
func PublicIssuerURL(baseDomain, realm string) string {
	return RealmIssuerURL(fmt.Sprintf("https://%s/keycloak", baseDomain), realm)
}

// NewAdminHTTPClient returns an HTTP client that authenticates against the
// administration API of the Keycloak at baseURL, with the client credentials
// of a service account in the master realm.
// ctx bounds the discovery request and the lifetime of token refreshes.
func NewAdminHTTPClient(ctx context.Context, baseURL, clientID, clientSecret string) (*http.Client, error) {
	provider, err := oidc.NewProvider(ctx, RealmIssuerURL(baseURL, MasterRealm))
	if err != nil {
		return nil, err
	}

	cfg := clientcredentials.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		TokenURL:     provider.Endpoint().TokenURL,
	}
	return cfg.Client(ctx), nil
}
