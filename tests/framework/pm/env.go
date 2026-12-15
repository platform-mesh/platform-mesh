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

package pm

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/platform-mesh/tests/framework/keycloak"

	"k8s.io/client-go/rest"
)

// Env is the Installation an e2e test runs against, built from its
// environment (see `task tilt:e2e` and contrib/tilt/env.sh): Kube, KCP and
// Keycloak as the functions of the same names, and the portal at
// PORTAL_BASE_URL, its certificate checked against the CA in MKCERT_CA_PATH,
// or the system's when that is not set. A missing variable fails t.
func Env(t testing.TB) Installation {
	t.Helper()
	portal := os.Getenv("PORTAL_BASE_URL")
	require.NotEmpty(t, portal, "PORTAL_BASE_URL is not set (%s)", hint)
	var roots *x509.CertPool
	if file := os.Getenv("MKCERT_CA_PATH"); file != "" {
		var err error
		roots, err = Roots(file)
		require.NoError(t, err, "MKCERT_CA_PATH")
	}
	return &env{
		kube:     Kube(t),
		kcp:      KCP(t, ""),
		keycloak: Keycloak(t),
		portal:   strings.TrimSuffix(portal, "/"),
		client: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
				// A transport with a TLS config of its own speaks
				// HTTP/1.1 and offers no protocol in the handshake,
				// and the gateway closes such a connection to the
				// subdomain of an organization.
				ForceAttemptHTTP2: true,
			},
		},
	}
}

type env struct {
	kube, kcp *rest.Config
	keycloak  keycloak.Client
	portal    string
	client    *http.Client
}

func (e *env) KCP(context.Context) (*rest.Config, error)            { return e.kcp, nil }
func (e *env) Kube(context.Context) (*rest.Config, error)           { return e.kube, nil }
func (e *env) Keycloak(context.Context) (keycloak.Client, error)    { return e.keycloak, nil }
func (e *env) Portal(context.Context) (string, *http.Client, error) { return e.portal, e.client, nil }
