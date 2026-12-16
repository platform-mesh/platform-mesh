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

package config

import (
	"testing"
	"time"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func TestDefaults(t *testing.T) {
	cfg := NewOperatorConfig()
	assert.Equal(t, "providers.platform-mesh.io", cfg.Providers.APIExportEndpointSliceName)
	assert.False(t, cfg.Connection.Enabled)
	assert.Equal(t, "connections.providers.platform-mesh.io", cfg.Connection.APIExportEndpointSliceName)
	assert.Equal(t, time.Hour, cfg.Providers.KubeconfigTokenExpiration)
	assert.Empty(t, cfg.Providers.KubeconfigServerURL)
	assert.Empty(t, cfg.KCP.Kubeconfig)
}

func TestAddFlags(t *testing.T) {
	cfg := NewOperatorConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	require.NoError(t, fs.Parse([]string{
		"--kcp-kubeconfig=/kcp-kubeconfig/kubeconfig",
		"--providers-apiexport-endpointslice-name=custom.providers.io",
		"--provider-kubeconfig-server-url=https://kcp.example.com",
		"--provider-kubeconfig-token-expiration=2h",
		"--controllers-connection-enabled",
		"--connection-kcp-external-url=https://kcp.public.example.com",
		"--connection-kcp-ca-bundle-path=/kcp-ca/ca.crt",
		"--connection-server-ca-dir=/server-ca",
		"--connection-allow-private-addresses",
	}))

	assert.Equal(t, "/kcp-kubeconfig/kubeconfig", cfg.KCP.Kubeconfig)
	assert.Equal(t, "custom.providers.io", cfg.Providers.APIExportEndpointSliceName)
	assert.Equal(t, "https://kcp.example.com", cfg.Providers.KubeconfigServerURL)
	assert.Equal(t, 2*time.Hour, cfg.Providers.KubeconfigTokenExpiration)
	assert.True(t, cfg.Connection.Enabled)
	assert.Equal(t, "https://kcp.public.example.com", cfg.Connection.KCPExternalURL)
	assert.Equal(t, "/kcp-ca/ca.crt", cfg.Connection.KCPCABundlePath)
	assert.Equal(t, "/server-ca", cfg.Connection.ServerCADir)
	assert.True(t, cfg.Connection.AllowPrivateAddresses)
}

func TestValidate(t *testing.T) {
	valid := func() OperatorConfig {
		cfg := NewOperatorConfig()
		cfg.KCP.Kubeconfig = "/kubeconfig"
		cfg.Providers.KubeconfigServerURL = "https://kcp.example.com"
		return cfg
	}

	cfg := valid()
	assert.NoError(t, cfg.Validate())

	cfg = valid()
	cfg.KCP.Kubeconfig = ""
	assert.ErrorContains(t, cfg.Validate(), "--kcp-kubeconfig")

	cfg = valid()
	cfg.Providers.APIExportEndpointSliceName = ""
	assert.ErrorContains(t, cfg.Validate(), "--providers-apiexport-endpointslice-name")

	cfg = valid()
	cfg.Providers.KubeconfigServerURL = ""
	assert.ErrorContains(t, cfg.Validate(), "--provider-kubeconfig-server-url")

	cfg = valid()
	cfg.Providers.KubeconfigTokenExpiration = time.Minute
	assert.ErrorContains(t, cfg.Validate(), "--provider-kubeconfig-token-expiration")

	cfg = valid()
	cfg.Connection.Enabled = true
	cfg.Connection.APIExportEndpointSliceName = ""
	assert.ErrorContains(t, cfg.Validate(), "--connection-apiexport-endpointslice-name")
	cfg.Connection.Enabled = false
	assert.NoError(t, cfg.Validate(), "the Connection slice is only required with the Connection controller")
}

func TestValidateProviders(t *testing.T) {
	cfg := NewOperatorConfig()
	cfg.Providers.KubeconfigServerURL = "https://kcp.example.com"
	// No kubeconfig path: callers that pass a rest config validate this part only.
	assert.NoError(t, cfg.Providers.Validate())

	cfg.Providers.KubeconfigServerURL = ""
	assert.ErrorContains(t, cfg.Providers.Validate(), "--provider-kubeconfig-server-url")
}

func TestIsProviderCluster(t *testing.T) {
	assert.True(t, IsProviderCluster(multicluster.ClusterName(ProvidersProviderName+ProviderSeparator+"2abc3def"), ProvidersProviderName))
	assert.False(t, IsProviderCluster(multicluster.ClusterName(ConnectionsProviderName+ProviderSeparator+"2abc3def"), ProvidersProviderName))
	assert.False(t, IsProviderCluster("2abc3def", ProvidersProviderName))
}

func TestLogicalClusterName(t *testing.T) {
	cases := []struct {
		name string
		in   multicluster.ClusterName
		want string
	}{
		{"prefixed", multicluster.ClusterName(ConnectionsProviderName + ProviderSeparator + "2abc3def"), "2abc3def"},
		{"unprefixed", "2abc3def", "2abc3def"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, LogicalClusterName(tc.in))
		})
	}
}
