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

package v1alpha1

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
)

const testCA = "-----BEGIN CERTIFICATE-----\ntest-ca\n-----END CERTIFICATE-----\n"

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func kubeconfig(clusterTLS string) string {
	return `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: https://kubeconfig.example:6443
` + clusterTLS + `
users:
- name: u
  user:
    token: kubeconfig-token
contexts:
- name: c
  context: {cluster: c, user: u}
current-context: c
`
}

// TestBuildConfigFromMetadataLegacyTLS pins the TLS behaviour for metadata
// written by listeners that do not set InsecureSkipTLSVerify (nil policy).
// It must stay unchanged so that new gateways keep working with schemas
// from old listeners during a rollout.
func TestBuildConfigFromMetadataLegacyTLS(t *testing.T) {
	tests := []struct {
		name         string
		metadata     ClusterMetadata
		wantInsecure bool
		wantCA       string
		wantServer   string
	}{
		{
			name:         "no CA is insecure",
			metadata:     ClusterMetadata{Host: "https://h"},
			wantInsecure: true,
		},
		{
			name:     "CA enables verification",
			metadata: ClusterMetadata{Host: "https://h", CA: &CAMetadata{Data: b64(testCA)}},
			wantCA:   testCA,
		},
		{
			name: "token auth without CA is insecure",
			metadata: ClusterMetadata{Host: "https://h", Auth: &AuthMetadata{
				Type: AuthTypeToken, Token: b64("t"),
			}},
			wantInsecure: true,
		},
		{
			name: "kubeconfig with inline CA uses the kubeconfig TLS settings",
			metadata: ClusterMetadata{Auth: &AuthMetadata{
				Type:       AuthTypeKubeconfig,
				Kubeconfig: b64(kubeconfig("    certificate-authority-data: " + b64(testCA))),
			}},
			wantCA: testCA,
		},
		{
			name: "kubeconfig with insecure-skip-tls-verify stays insecure",
			metadata: ClusterMetadata{Auth: &AuthMetadata{
				Type:       AuthTypeKubeconfig,
				Kubeconfig: b64(kubeconfig("    insecure-skip-tls-verify: true")),
			}},
			wantInsecure: true,
		},
		{
			name: "kubeconfig replaces metadata CA",
			metadata: ClusterMetadata{CA: &CAMetadata{Data: b64("other")}, Auth: &AuthMetadata{
				Type:       AuthTypeKubeconfig,
				Kubeconfig: b64(kubeconfig("    certificate-authority-data: " + b64(testCA))),
			}},
			wantCA: testCA,
		},
		{
			name: "kubeconfig tls-server-name is kept",
			metadata: ClusterMetadata{Auth: &AuthMetadata{
				Type:       AuthTypeKubeconfig,
				Kubeconfig: b64(kubeconfig("    certificate-authority-data: " + b64(testCA) + "\n    tls-server-name: kcp.internal")),
			}},
			wantCA:     testCA,
			wantServer: "kcp.internal",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := BuildRestConfigFromMetadata(tt.metadata)
			require.NoError(t, err)
			assert.Equal(t, tt.wantInsecure, cfg.Insecure, "Insecure")
			assert.Equal(t, tt.wantCA, string(cfg.CAData), "CAData")
			assert.Equal(t, tt.wantServer, cfg.ServerName, "ServerName")
		})
	}
}

func TestBuildClusterMetadataFromConfig(t *testing.T) {
	md, err := BuildClusterMetadataFromConfig(&rest.Config{
		Host:        "https://h",
		BearerToken: "t",
		TLSClientConfig: rest.TLSClientConfig{
			CAData: []byte(testCA),
		},
	})
	require.NoError(t, err)
	require.NotNil(t, md.CA)
	assert.Equal(t, b64(testCA), md.CA.Data)
	assert.Equal(t, AuthTypeToken, md.Auth.Type)

	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte(testCA), 0o600))
	md, err = BuildClusterMetadataFromConfig(&rest.Config{
		Host:            "https://h",
		TLSClientConfig: rest.TLSClientConfig{CAFile: caFile},
	})
	require.NoError(t, err)
	require.NotNil(t, md.CA, "a CA file is inlined; the gateway cannot read the listener's files")
	assert.Equal(t, b64(testCA), md.CA.Data)
	require.NotNil(t, md.InsecureSkipTLSVerify, "metadata always carries an explicit policy")
	assert.False(t, *md.InsecureSkipTLSVerify)

	md, err = BuildClusterMetadataFromConfig(&rest.Config{
		Host:            "https://h",
		TLSClientConfig: rest.TLSClientConfig{Insecure: true, ServerName: "kcp.internal"},
	})
	require.NoError(t, err)
	assert.True(t, *md.InsecureSkipTLSVerify)
	assert.Equal(t, "kcp.internal", md.TLSServerName)

	_, err = BuildClusterMetadataFromConfig(&rest.Config{
		Host:            "https://h",
		TLSClientConfig: rest.TLSClientConfig{CAFile: filepath.Join(t.TempDir(), "missing")},
	})
	assert.Error(t, err, "an unreadable CA file must fail instead of silently disabling verification")
}

func TestBuildConfigFromMetadataTLSPolicy(t *testing.T) {
	verify, skip := ptr.To(false), ptr.To(true)
	kc := func(tls string) *AuthMetadata {
		return &AuthMetadata{Type: AuthTypeKubeconfig, Kubeconfig: b64(kubeconfig(tls))}
	}

	tests := []struct {
		name         string
		metadata     ClusterMetadata
		wantInsecure bool
		wantCA       string
		wantServer   string
	}{
		{
			name:     "no CA verifies against system roots",
			metadata: ClusterMetadata{Host: "https://h", InsecureSkipTLSVerify: verify},
		},
		{
			name: "token auth without CA verifies against system roots",
			metadata: ClusterMetadata{Host: "https://h", InsecureSkipTLSVerify: verify, Auth: &AuthMetadata{
				Type: AuthTypeToken, Token: b64("t"),
			}},
		},
		{
			name:     "CA is used",
			metadata: ClusterMetadata{Host: "https://h", InsecureSkipTLSVerify: verify, CA: &CAMetadata{Data: b64(testCA)}},
			wantCA:   testCA,
		},
		{
			name:         "explicit opt-out is insecure and drops the CA",
			metadata:     ClusterMetadata{Host: "https://h", InsecureSkipTLSVerify: skip, CA: &CAMetadata{Data: b64(testCA)}},
			wantInsecure: true,
		},
		{
			name:       "server name override",
			metadata:   ClusterMetadata{Host: "https://10.0.0.1", InsecureSkipTLSVerify: verify, TLSServerName: "api.internal"},
			wantServer: "api.internal",
		},
		{
			name:     "kubeconfig CA is kept",
			metadata: ClusterMetadata{InsecureSkipTLSVerify: verify, Auth: kc("    certificate-authority-data: " + b64(testCA))},
			wantCA:   testCA,
		},
		{
			name: "kubeconfig CA wins over metadata CA",
			metadata: ClusterMetadata{InsecureSkipTLSVerify: verify, CA: &CAMetadata{Data: b64("other")},
				Auth: kc("    certificate-authority-data: " + b64(testCA))},
			wantCA: testCA,
		},
		{
			name: "metadata CA fills a kubeconfig without CA",
			metadata: ClusterMetadata{InsecureSkipTLSVerify: verify, CA: &CAMetadata{Data: b64(testCA)},
				Auth: kc("")},
			wantCA: testCA,
		},
		{
			name:         "kubeconfig insecure-skip-tls-verify is kept",
			metadata:     ClusterMetadata{InsecureSkipTLSVerify: verify, Auth: kc("    insecure-skip-tls-verify: true")},
			wantInsecure: true,
		},
		{
			name: "server name override wins over kubeconfig",
			metadata: ClusterMetadata{InsecureSkipTLSVerify: verify, TLSServerName: "override",
				Auth: kc("    certificate-authority-data: " + b64(testCA) + "\n    tls-server-name: kcp.internal")},
			wantCA:     testCA,
			wantServer: "override",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := BuildRestConfigFromMetadata(tt.metadata)
			require.NoError(t, err)
			assert.Equal(t, tt.wantInsecure, cfg.Insecure, "Insecure")
			assert.Equal(t, tt.wantCA, string(cfg.CAData), "CAData")
			assert.Equal(t, tt.wantServer, cfg.ServerName, "ServerName")
		})
	}
}

func TestBuildClusterMetadataFromClusterAccessSetsTLSPolicy(t *testing.T) {
	md, err := BuildClusterMetadataFromClusterAccess(t.Context(), ClusterAccess{Spec: ClusterAccessSpec{
		Host: "https://h", TLSServerName: "api.internal",
	}}, nil)
	require.NoError(t, err)
	require.NotNil(t, md.InsecureSkipTLSVerify)
	assert.False(t, *md.InsecureSkipTLSVerify)
	assert.Equal(t, "api.internal", md.TLSServerName)

	md, err = BuildClusterMetadataFromClusterAccess(t.Context(), ClusterAccess{Spec: ClusterAccessSpec{
		Host: "https://h", InsecureSkipTLSVerify: true,
	}}, nil)
	require.NoError(t, err)
	assert.True(t, *md.InsecureSkipTLSVerify)
}

// With a TLS policy, a host without a scheme defaults to https and plain http
// needs the opt-out. Metadata without a policy keeps the legacy behaviour.
func TestBuildConfigFromMetadataEnforcesHTTPS(t *testing.T) {
	verify, skip := ptr.To(false), ptr.To(true)
	token := &AuthMetadata{Type: AuthTypeToken, Token: b64("t")}

	tests := []struct {
		name     string
		metadata ClusterMetadata
		wantHost string
		wantErr  bool
	}{
		{name: "no scheme, token auth, no CA", metadata: ClusterMetadata{Host: "kcp:6443", Auth: token, InsecureSkipTLSVerify: verify}, wantHost: "https://kcp:6443"},
		{name: "no scheme, with CA", metadata: ClusterMetadata{Host: "kcp:6443", CA: &CAMetadata{Data: b64(testCA)}, InsecureSkipTLSVerify: verify}, wantHost: "https://kcp:6443"},
		{name: "no scheme, opt-out", metadata: ClusterMetadata{Host: "kcp:6443", Auth: token, InsecureSkipTLSVerify: skip}, wantHost: "https://kcp:6443"},
		{name: "https is kept", metadata: ClusterMetadata{Host: "https://kcp:6443/clusters/root", Auth: token, InsecureSkipTLSVerify: verify}, wantHost: "https://kcp:6443/clusters/root"},
		{name: "plain http is rejected", metadata: ClusterMetadata{Host: "http://kcp:6443", Auth: token, InsecureSkipTLSVerify: verify}, wantErr: true},
		{name: "plain http with opt-out", metadata: ClusterMetadata{Host: "http://kcp:6443", Auth: token, InsecureSkipTLSVerify: skip}, wantHost: "http://kcp:6443"},
		{name: "plain http from a kubeconfig is rejected", metadata: ClusterMetadata{InsecureSkipTLSVerify: verify, Auth: &AuthMetadata{
			Type: AuthTypeKubeconfig, Kubeconfig: b64(strings.Replace(kubeconfig(""), "https://", "http://", 1)),
		}}, wantErr: true},
		{name: "legacy metadata without policy keeps the host (insecure, so client-go uses https)", metadata: ClusterMetadata{Host: "kcp:6443", Auth: token}, wantHost: "kcp:6443"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := BuildRestConfigFromMetadata(tt.metadata)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantHost, cfg.Host)
			u, _, err := rest.DefaultServerUrlFor(cfg)
			require.NoError(t, err)
			if !strings.HasPrefix(tt.wantHost, "http://") {
				assert.Equal(t, "https", u.Scheme, "client-go must not fall back to plain http")
			}
		})
	}
}
