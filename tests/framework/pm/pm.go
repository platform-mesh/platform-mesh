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

// Package pm gives the e2e tests the Platform Mesh they run against: the
// runtime cluster from KUBECONFIG (context KIND_CONTEXT when set) and kcp
// from ADMIN_KUBECONFIG, and Keycloak from KEYCLOAK_BASE_URL, or Dex from
// DEX_ISSUER_URL when the organizations share that as issuer. On a Tilt
// cluster, `task tilt:e2e` and `task tilt:e2e:dex` set them all.
//
//	cl, err := client.New(pm.Kube(t), client.Options{Scheme: scheme.New(t)})
//	orgs, err := client.New(pm.KCP(t, "root:orgs"), client.Options{Scheme: scheme.New(t)})
//	kc := pm.Keycloak(t)
package pm

import (
	"crypto/x509"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/platform-mesh/tests/framework/dex"
	"go.platform-mesh.io/platform-mesh/tests/framework/keycloak"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const hint = "the e2e tests run against a deployed Platform Mesh; on a Tilt cluster run `task tilt:e2e`"

// Kube is the config of the runtime cluster, where the operators and the
// PlatformMesh resource live.
func Kube(t testing.TB) *rest.Config {
	t.Helper()
	require.NotEmpty(t, os.Getenv("KUBECONFIG"), "KUBECONFIG is not set (%s)", hint)
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(),
		&clientcmd.ConfigOverrides{CurrentContext: os.Getenv("KIND_CONTEXT")},
	).ClientConfig()
	require.NoError(t, err, "loading KUBECONFIG")
	return cfg
}

// KCP is the kcp admin config scoped to the workspace at path, or to no
// workspace when path is empty.
func KCP(t testing.TB, path string) *rest.Config {
	t.Helper()
	file := os.Getenv("ADMIN_KUBECONFIG")
	require.NotEmpty(t, file, "ADMIN_KUBECONFIG is not set (%s)", hint)
	// The "base" context points at the front-proxy without a workspace.
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: file},
		&clientcmd.ConfigOverrides{CurrentContext: "base"},
	).ClientConfig()
	require.NoError(t, err, "loading ADMIN_KUBECONFIG")
	cfg.Host = strings.TrimSuffix(cfg.Host, "/")
	if path != "" {
		cfg.Host += "/clusters/" + path
	}
	return cfg
}

// Keycloak is the admin client of the Keycloak at KEYCLOAK_BASE_URL, logging
// in with KEYCLOAK_ADMIN_USER and KEYCLOAK_ADMIN_PASSWORD. Its certificate is
// checked against the CA in MKCERT_CA_PATH, or the system's when that is not
// set.
func Keycloak(t testing.TB) keycloak.Client {
	t.Helper()
	env := func(name string) string {
		v := os.Getenv(name)
		require.NotEmpty(t, v, "%s is not set (%s)", name, hint)
		return v
	}
	var roots *x509.CertPool
	if file := os.Getenv("MKCERT_CA_PATH"); file != "" {
		var err error
		roots, err = Roots(file)
		require.NoError(t, err, "MKCERT_CA_PATH")
	}
	return keycloak.New(env("KEYCLOAK_BASE_URL"), env("KEYCLOAK_ADMIN_USER"), env("KEYCLOAK_ADMIN_PASSWORD"), roots)
}

// HasDex tells whether the Platform Mesh has a Dex its organizations share
// as issuer, which DEX_ISSUER_URL says. Such an installation has no Keycloak.
func HasDex() bool {
	return os.Getenv("DEX_ISSUER_URL") != ""
}

// Dex is the client that logs users in to the Dex at DEX_ISSUER_URL, through
// its OIDC client DEX_CLIENT_ID with DEX_CLIENT_SECRET. Its certificate is
// checked like Keycloak's.
func Dex(t testing.TB) dex.Client {
	t.Helper()
	env := func(name string) string {
		v := os.Getenv(name)
		require.NotEmpty(t, v, "%s is not set (%s)", name, hint)
		return v
	}
	var roots *x509.CertPool
	if file := os.Getenv("MKCERT_CA_PATH"); file != "" {
		var err error
		roots, err = Roots(file)
		require.NoError(t, err, "MKCERT_CA_PATH")
	}
	return dex.New(env("DEX_ISSUER_URL"), env("DEX_CLIENT_ID"), env("DEX_CLIENT_SECRET"), roots)
}

// Kubeconfig is Reachable for an e2e test: the config of a kubeconfig a
// component wrote for use inside the cluster, with its server replaced by
// the front-proxy of ADMIN_KUBECONFIG so the test host can reach it.
func Kubeconfig(t testing.TB, kubeconfig []byte, fallbackPath string) *rest.Config {
	t.Helper()
	cfg, err := Reachable(KCP(t, ""), kubeconfig, fallbackPath)
	require.NoError(t, err)
	return cfg
}
