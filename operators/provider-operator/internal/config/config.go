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
	"errors"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// OperatorConfig holds the provider-operator flags.
type OperatorConfig struct {
	KCP        KCPConfig
	Providers  ProvidersConfig
	Connection ConnectionConfig
}

// KCPConfig configures how the operator reaches kcp.
type KCPConfig struct {
	// Kubeconfig is the path of the operator's kcp kubeconfig. Its server must point at
	// the workspace holding the APIExportEndpointSlice (root:platform-mesh-system).
	Kubeconfig string
}

// ProvidersConfig configures the Provider controller.
type ProvidersConfig struct {
	// APIExportEndpointSliceName is the providers.platform-mesh.io APIExportEndpointSlice
	// in the workspace KCP.Kubeconfig points at.
	APIExportEndpointSliceName string

	// KubeconfigServerURL is the kcp base URL written into provider kubeconfigs, without
	// a /clusters path. Empty uses the server of KCP.Kubeconfig. Provider.spec.hostOverride
	// takes precedence.
	KubeconfigServerURL string

	// KubeconfigTokenExpiration is the requested lifetime of the token in a provider
	// kubeconfig. The token is renewed after two thirds of it.
	KubeconfigTokenExpiration time.Duration
}

// Multi-provider wiring. The manager runs on a multi-provider holding one
// apiexport provider per APIExportEndpointSlice, registered under these
// names. Cluster names engaged through a provider are prefixed with its name
// and ProviderSeparator, e.g. "providers#2abc3def".
const (
	ProviderSeparator = "#"
	// ProvidersProviderName is the apiexport provider for the
	// providers.platform-mesh.io APIExportEndpointSlice.
	ProvidersProviderName = "providers"
	// ConnectionsProviderName is the apiexport provider for the
	// connections.providers.platform-mesh.io APIExportEndpointSlice.
	ConnectionsProviderName = "connections"
)

// IsProviderCluster reports whether the cluster name was engaged through the
// multi-provider's provider registered as providerName.
func IsProviderCluster(name multicluster.ClusterName, providerName string) bool {
	return strings.HasPrefix(string(name), providerName+ProviderSeparator)
}

// LogicalClusterName strips the multi-provider prefix
// ("<provider-name><separator>") from a cluster name, leaving the kcp
// logical cluster name.
func LogicalClusterName(name multicluster.ClusterName) string {
	if _, lc, found := strings.Cut(string(name), ProviderSeparator); found {
		return lc
	}
	return string(name)
}

// ConnectionConfig configures the Connection controller, which drives
// the /connect handshake against remote providers agent servers.
//
// KCPKubeconfig is the operator's own kcp credential, scoped to the
// connections.providers.platform-mesh.io APIExport. KCPExternalURL and
// KCPCABundlePath are not the operator's credential; they are
// propagated into the /connect handshake body so the remote provider's
// cluster can reach and trust PM's kcp.
type ConnectionConfig struct {
	// Enabled turns the Connection controller on.
	Enabled bool

	// KCPKubeconfig is the on-disk path to the operator's kcp kubeconfig.
	KCPKubeconfig string

	// APIExportEndpointSliceName is the connections.providers.platform-mesh.io
	// APIExportEndpointSlice in the workspace KCP.Kubeconfig points at.
	APIExportEndpointSliceName string

	// KCPExternalURL is the publicly-reachable kcp URL propagated to
	// remote provider clusters in the /connect handshake body. Required
	// for the handshake.
	KCPExternalURL string

	// KCPCABundlePath is the path to a PEM-encoded CA bundle mounted into
	// the operator's filesystem. Used as kcpCABundle in the /connect
	// handshake body so the remote provider's cluster can trust kcp.
	KCPCABundlePath string
}

func NewOperatorConfig() OperatorConfig {
	return OperatorConfig{
		Providers: ProvidersConfig{
			APIExportEndpointSliceName: "providers.platform-mesh.io",
			KubeconfigTokenExpiration:  time.Hour,
		},
		Connection: ConnectionConfig{
			APIExportEndpointSliceName: "connections.providers.platform-mesh.io",
		},
	}
}

func (c *OperatorConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.KCP.Kubeconfig, "kcp-kubeconfig", c.KCP.Kubeconfig, "Path of the kcp kubeconfig. Its server must point at the workspace of the providers APIExportEndpointSlice")

	fs.StringVar(&c.Providers.APIExportEndpointSliceName, "providers-apiexport-endpointslice-name", c.Providers.APIExportEndpointSliceName, "Name of the providers.platform-mesh.io APIExportEndpointSlice")
	fs.StringVar(&c.Providers.KubeconfigServerURL, "provider-kubeconfig-server-url", c.Providers.KubeconfigServerURL, "kcp base URL written into provider kubeconfigs (default: the server of --kcp-kubeconfig)")
	fs.DurationVar(&c.Providers.KubeconfigTokenExpiration, "provider-kubeconfig-token-expiration", c.Providers.KubeconfigTokenExpiration, "Lifetime of the token in provider kubeconfigs; it is renewed after two thirds of it")

	fs.BoolVar(&c.Connection.Enabled, "controllers-connection-enabled", c.Connection.Enabled, "Enable the Connection controller")
	fs.StringVar(&c.Connection.KCPKubeconfig, "connection-kcp-kubeconfig", c.Connection.KCPKubeconfig, "Path to the Connection controller's kcp kubeconfig, scoped to the connections.providers.platform-mesh.io APIExport")
	fs.StringVar(&c.Connection.APIExportEndpointSliceName, "connection-apiexport-endpoint-slice-name", c.Connection.APIExportEndpointSliceName, "Name of the connections.providers.platform-mesh.io APIExportEndpointSlice")
	fs.StringVar(&c.Connection.KCPExternalURL, "connection-kcp-external-url", c.Connection.KCPExternalURL, "Publicly-reachable kcp URL propagated into the /connect handshake body")
	fs.StringVar(&c.Connection.KCPCABundlePath, "connection-kcp-ca-bundle-path", c.Connection.KCPCABundlePath, "Path to a PEM-encoded kcp CA bundle propagated into the /connect handshake body")
}

// Validate reports flags that are missing or out of range.
func (c *OperatorConfig) Validate() error {
	var errs []error
	if c.KCP.Kubeconfig == "" {
		errs = append(errs, errors.New("--kcp-kubeconfig is required"))
	}
	if c.Providers.APIExportEndpointSliceName == "" {
		errs = append(errs, errors.New("--providers-apiexport-endpointslice-name must not be empty"))
	}
	if c.Connection.Enabled && c.Connection.APIExportEndpointSliceName == "" {
		errs = append(errs, errors.New("--connection-apiexport-endpoint-slice-name must not be empty"))
	}
	if c.Providers.KubeconfigTokenExpiration < 10*time.Minute {
		errs = append(errs, errors.New("--provider-kubeconfig-token-expiration must be at least 10m"))
	}
	return errors.Join(errs...)
}
