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

package cluster

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pmgatewayv1alpha1 "go.platform-mesh.io/apis/gateway/v1alpha1"
	utilscontext "go.platform-mesh.io/kubernetes-graphql-gateway/gateway/utils/context"

	"k8s.io/client-go/rest"
)

func TestNewRejectsServiceAccountModeWithoutServiceAccountCredentials(t *testing.T) {
	tests := []struct {
		name string
		auth *pmgatewayv1alpha1.AuthMetadata
	}{
		{name: "missing auth"},
		{
			name: "wrong auth type",
			auth: &pmgatewayv1alpha1.AuthMetadata{
				Type:  pmgatewayv1alpha1.AuthTypeToken,
				Token: "dG9rZW4=",
			},
		},
		{
			name: "empty service account token",
			auth: &pmgatewayv1alpha1.AuthMetadata{Type: pmgatewayv1alpha1.AuthTypeServiceAccount},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(t.Context(), "trusted", &pmgatewayv1alpha1.ClusterMetadata{
				Host:                "https://localhost:6443",
				RequestIdentityMode: pmgatewayv1alpha1.RequestIdentityModeServiceAccount,
				Auth:                tt.auth,
			}, Options{})
			if err == nil || !strings.Contains(err.Error(), "requires ServiceAccount credentials") {
				t.Fatalf("New() error = %v, want missing ServiceAccount credentials error", err)
			}
		})
	}
}

// buildRestCfg calls BuildRestConfigFromMetadata with a minimal valid metadata,
// then applies Options the same way cluster.New does — without the full
// controller-runtime client setup which requires a reachable API server.
func applyOptions(t *testing.T, opts Options) *rest.Config {
	t.Helper()
	metadata := pmgatewayv1alpha1.ClusterMetadata{
		Host: "https://localhost:6443",
	}
	cfg, err := pmgatewayv1alpha1.BuildRestConfigFromMetadata(metadata)
	if err != nil {
		t.Fatalf("BuildRestConfigFromMetadata: %v", err)
	}
	if opts.KubernetesQPS > 0 {
		cfg.QPS = opts.KubernetesQPS
	}
	if opts.KubernetesBurst > 0 {
		cfg.Burst = opts.KubernetesBurst
	}
	return cfg
}

func TestOptions_nonZeroValuesApplied(t *testing.T) {
	cfg := applyOptions(t, Options{KubernetesQPS: 50, KubernetesBurst: 100})
	if cfg.QPS != 50 {
		t.Errorf("QPS = %v, want 50", cfg.QPS)
	}
	if cfg.Burst != 100 {
		t.Errorf("Burst = %v, want 100", cfg.Burst)
	}
}

func TestOptions_zeroLeavesClientGoDefaults(t *testing.T) {
	// Build baseline with zero options to capture what BuildRestConfigFromMetadata sets.
	baseline := applyOptions(t, Options{})
	cfg := applyOptions(t, Options{KubernetesQPS: 0, KubernetesBurst: 0})
	if cfg.QPS != baseline.QPS {
		t.Errorf("QPS = %v, want baseline %v", cfg.QPS, baseline.QPS)
	}
	if cfg.Burst != baseline.Burst {
		t.Errorf("Burst = %v, want baseline %v", cfg.Burst, baseline.Burst)
	}
}

func TestRequestBasePath(t *testing.T) {
	tests := []struct {
		host string
		want string
	}{
		{host: "https://kcp", want: ""},
		{host: "https://kcp/", want: ""},
		{host: "https://kcp/clusters/root:org", want: "/clusters/root:org"},
		{host: "https://kcp/clusters/root:org/", want: "/clusters/root:org"},
		{host: "https://kcp/services/ws/clusters/cl", want: "/services/ws/clusters/cl"},
		{host: "kcp:6443", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			got, err := requestBasePath(&rest.Config{Host: tt.host})
			if err != nil {
				t.Fatalf("requestBasePath(%q) error: %v", tt.host, err)
			}
			if got != tt.want {
				t.Errorf("requestBasePath(%q) = %q, want %q", tt.host, got, tt.want)
			}
		})
	}
}

// TestCredentialSelection checks end to end which credential reaches the API
// server: discovery uses the admin credential, everything else the caller's
// token — including resources whose names look like API roots, and including
// clusters whose request prefix only comes from a kubeconfig.
func TestCredentialSelection(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{} // path -> Authorization header
	// TLS: clientcmd only applies kubeconfig credentials to TLS servers.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	caB64 := base64.StdEncoding.EncodeToString(caPEM)

	const prefix = "/clusters/root:org"
	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: %s%s
    certificate-authority-data: %s
users:
- name: u
  user:
    token: admin-token
contexts:
- name: c
  context: {cluster: c, user: u}
current-context: c
`, srv.URL, prefix, caB64)

	metadataVariants := map[string]*pmgatewayv1alpha1.ClusterMetadata{
		"host in metadata": {
			Host: srv.URL + prefix,
			CA:   &pmgatewayv1alpha1.CAMetadata{Data: caB64},
			Auth: &pmgatewayv1alpha1.AuthMetadata{
				Type:  pmgatewayv1alpha1.AuthTypeToken,
				Token: base64.StdEncoding.EncodeToString([]byte("admin-token")),
			},
		},
		"host only from kubeconfig": {
			Auth: &pmgatewayv1alpha1.AuthMetadata{
				Type:       pmgatewayv1alpha1.AuthTypeKubeconfig,
				Kubeconfig: base64.StdEncoding.EncodeToString([]byte(kubeconfig)),
			},
		},
	}

	requests := []struct {
		path string
		want string
	}{
		{path: prefix + "/api", want: "Bearer admin-token"},
		{path: prefix + "/apis/apps/v1", want: "Bearer admin-token"},
		{path: prefix + "/openapi/v3", want: "Bearer admin-token"},
		{path: prefix + "/api/v1/namespaces/ns/secrets/api", want: "Bearer user-token"},
		{path: prefix + "/api/v1/namespaces/openapi", want: "Bearer user-token"},
		{path: prefix + "/apis/apps/v1/namespaces/ns/deployments/apis", want: "Bearer user-token"},
	}

	for name, metadata := range metadataVariants {
		t.Run(name, func(t *testing.T) {
			cl, err := New(t.Context(), "test", metadata, Options{})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			httpClient, err := rest.HTTPClientFor(cl.RestConfig())
			if err != nil {
				t.Fatalf("HTTPClientFor: %v", err)
			}

			ctx := utilscontext.SetToken(t.Context(), "user-token")
			for _, tt := range requests {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+tt.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := httpClient.Do(req)
				if err != nil {
					t.Fatalf("GET %s: %v", tt.path, err)
				}
				_ = resp.Body.Close()

				mu.Lock()
				got := seen[tt.path]
				mu.Unlock()
				if got != tt.want {
					t.Errorf("GET %s used %q, want %q", tt.path, got, tt.want)
				}
			}
		})
	}
}

// TestBackendTLSPolicy checks that both the admin (discovery) and the
// caller-token (resource) connections honour the TLS policy from the
// cluster metadata, and that a failed verification is an error rather than
// a fallback to an unverified connection.
func TestBackendTLSPolicy(t *testing.T) {
	var hits sync.Map
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Store(r.URL.Path, true)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	trustedCA := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))

	// All httptest servers share one certificate, so generate an unrelated CA.
	wrongCA := base64.StdEncoding.EncodeToString(selfSignedCAPEM(t))

	verify, skip := false, true
	tests := []struct {
		name    string
		ca      string
		policy  *bool
		wantErr bool
	}{
		{name: "trusted CA", ca: trustedCA, policy: &verify},
		{name: "wrong CA fails", ca: wrongCA, policy: &verify, wantErr: true},
		{name: "no CA verifies against system roots and fails", policy: &verify, wantErr: true},
		{name: "explicit opt-out", policy: &skip},
		{name: "legacy metadata without policy stays unverified", policy: nil},
		{name: "legacy metadata with CA verifies", ca: trustedCA, policy: nil},
		{name: "legacy metadata with wrong CA fails", ca: wrongCA, policy: nil, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			md := &pmgatewayv1alpha1.ClusterMetadata{
				Host:                  srv.URL,
				InsecureSkipTLSVerify: tt.policy,
				Auth: &pmgatewayv1alpha1.AuthMetadata{
					Type:  pmgatewayv1alpha1.AuthTypeToken,
					Token: base64.StdEncoding.EncodeToString([]byte("admin-token")),
				},
			}
			if tt.ca != "" {
				md.CA = &pmgatewayv1alpha1.CAMetadata{Data: tt.ca}
			}
			cl, err := New(t.Context(), "test", md, Options{})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			httpClient, err := rest.HTTPClientFor(cl.RestConfig())
			if err != nil {
				t.Fatalf("HTTPClientFor: %v", err)
			}

			ctx := utilscontext.SetToken(t.Context(), "user-token")
			for _, path := range []string{"/api", "/api/v1/namespaces/ns/configmaps/x"} {
				hits.Delete(path)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := httpClient.Do(req)
				if err == nil {
					_ = resp.Body.Close()
				}
				_, reached := hits.Load(path)
				if tt.wantErr {
					if err == nil || !strings.Contains(err.Error(), "certificate") {
						t.Errorf("GET %s: err = %v, want a certificate verification error", path, err)
					}
					if reached {
						t.Errorf("GET %s reached the server despite failed verification", path)
					}
				} else if err != nil || !reached {
					t.Errorf("GET %s: err = %v, reached = %v; want success", path, err, reached)
				}
			}
		})
	}
}

func selfSignedCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "unrelated-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
