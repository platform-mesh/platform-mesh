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

package kubetls

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"k8s.io/client-go/rest"
)

func TestSameServer(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"https://kubernetes.default.svc", "https://kubernetes.default.svc", true},
		{"https://kubernetes.default.svc", "https://kubernetes.default.svc:443/", true},
		{"https://kcp:6443/clusters/root", "https://KCP:6443/clusters/root:org", true},
		{"https://kubernetes.default.svc", "https://10.96.0.1", false},
		{"https://kcp:6443", "https://kcp:8443", false},
		{"https://kcp", "http://kcp", false},
		{"https://kcp", "", false},
		{"https://kcp:6443", "kcp:6443", true},
		{"https://kcp", "kcp", true},
		{"https://kubernetes.default.svc", "https://kubernetes.default.svc.cluster.local:443", true},
		{"https://kubernetes", "https://kubernetes.default.svc", true},
		{"https://kubernetes.default.svc", "https://kubernetes.default.svc:6443", false},
		{"https://kubernetes.default.evil.example", "https://kubernetes.default.svc", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, SameServer(tt.a, tt.b), "SameServer(%q, %q)", tt.a, tt.b)
	}
}

func TestSameServerInClusterAddress(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.96.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")
	assert.True(t, SameServer("https://10.96.0.1:443", "https://kubernetes.default.svc"))
	assert.True(t, SameServer("https://10.96.0.1", "https://kubernetes.default.svc.cluster.local"))
	assert.False(t, SameServer("https://10.96.0.2", "https://kubernetes.default.svc"))
}

func TestCADataFor(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte("ca"), 0o600))

	got, err := CADataFor(&rest.Config{Host: "https://h", TLSClientConfig: rest.TLSClientConfig{CAFile: caFile}}, "https://h:443")
	require.NoError(t, err)
	assert.Equal(t, "ca", string(got))

	got, err = CADataFor(&rest.Config{Host: "https://h", TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca")}}, "https://other")
	require.NoError(t, err)
	assert.Nil(t, got)

	got, err = CADataFor(nil, "https://h")
	require.NoError(t, err)
	assert.Nil(t, got)

	_, err = CADataFor(&rest.Config{Host: "https://h", TLSClientConfig: rest.TLSClientConfig{CAFile: filepath.Join(t.TempDir(), "missing")}}, "https://h")
	assert.Error(t, err)
}
