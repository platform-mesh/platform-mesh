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

package connection

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
)

// writeConfigMapMount lays out dir like a mounted ConfigMap: each key is a
// symlink into a ..data directory.
func writeConfigMapMount(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	data := filepath.Join(dir, "..2026_01_01_00_00_00.000000000")
	require.NoError(t, os.Mkdir(data, 0o755))
	require.NoError(t, os.Symlink(filepath.Base(data), filepath.Join(dir, "..data")))
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(data, name), content, 0o600))
		require.NoError(t, os.Symlink(filepath.Join("..data", name), filepath.Join(dir, name)))
	}
}

// writeServerCA puts srv's certificate into a fresh CA directory.
func writeServerCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	dir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ca.crt"), caPEM, 0o600))
	return dir
}

func newOKServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNewHTTPClientTrustsCADir(t *testing.T) {
	srv := newOKServer(t)
	dir := t.TempDir()
	writeConfigMapMount(t, dir, map[string][]byte{
		"ca.crt":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}),
		"README.md": []byte("not a certificate"),
	})

	cl, err := newHTTPClient(dir, true)
	require.NoError(t, err)
	resp, err := cl.Get(srv.URL)
	require.NoError(t, err, "GET with the CA from the directory")
	_ = resp.Body.Close()
}

func TestNewHTTPClientWithoutCADirUsesSystemCAs(t *testing.T) {
	srv := newOKServer(t)

	cl, err := newHTTPClient("", true)
	require.NoError(t, err)
	resp, err := cl.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	assert.Error(t, err, "GET to a server with an untrusted certificate succeeded")
}

func TestNewHTTPClientWithEmptyCADirUsesSystemCAs(t *testing.T) {
	srv := newOKServer(t)
	dir := t.TempDir()
	writeConfigMapMount(t, dir, map[string][]byte{"ca.crt": []byte("not a certificate")})

	cl, err := newHTTPClient(dir, true)
	require.NoError(t, err)
	resp, err := cl.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	assert.Error(t, err, "GET to a server with an untrusted certificate succeeded")
}

func TestNewHTTPClientRejectsMissingCADir(t *testing.T) {
	_, err := newHTTPClient(filepath.Join(t.TempDir(), "missing"), true)
	assert.Error(t, err)
}

func TestNewHTTPClientDoesNotFollowRedirects(t *testing.T) {
	var followed bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/target" {
			followed = true
			return
		}
		http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	cl, err := newHTTPClient(writeServerCA(t, srv), true)
	require.NoError(t, err)
	resp, err := cl.Post(srv.URL+"/start", "application/json", strings.NewReader("{}"))
	require.NoError(t, err)
	_ = resp.Body.Close()

	assert.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode, "the redirect itself is returned")
	assert.False(t, followed, "the redirect was followed")
}

func TestNewHTTPClientRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)

	cl, err := newHTTPClient(writeServerCA(t, srv), false)
	require.NoError(t, err)
	resp, err := cl.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, agentclient.ErrNonPublicAddress)
	assert.NotContains(t, dialErrorForStatus(err).Error(), "127.0.0.1", "the status message names the resolved address")
}

func TestNewHTTPClientRefusesProxyWithoutFlag(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")

	_, err := newHTTPClient("", false)
	require.ErrorContains(t, err, "--connection-allow-private-addresses")

	_, err = newHTTPClient("", true)
	require.NoError(t, err)
}
