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

// The operator serves several APIExports through one multi-provider. Each
// export's apiexport provider is registered under one of these names, and the
// multi-provider prefixes the names of the clusters it engages with the
// provider name and ProviderSeparator.
const (
	ProviderSeparator       = "#"
	ProvidersProviderName   = "providers"
	ConnectionsProviderName = "connections"
)

// IsProviderCluster reports whether the multi-provider cluster name belongs to
// the apiexport provider registered as providerName.
func IsProviderCluster(name multicluster.ClusterName, providerName string) bool {
	return strings.HasPrefix(string(name), providerName+ProviderSeparator)
}

// LogicalClusterName strips the multi-provider prefix from name, leaving the
// kcp logical cluster name. Names without a prefix are returned as they are.
func LogicalClusterName(name multicluster.ClusterName) string {
	if _, logicalCluster, found := strings.Cut(string(name), ProviderSeparator); found {
		return logicalCluster
	}
	return string(name)
}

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

	// KubeconfigServerURL is the external kcp front-proxy URL written into provider
	// kubeconfigs, without a /clusters path. Provider.spec.hostOverride takes precedence.
	KubeconfigServerURL string

	// KubeconfigTokenExpiration is the requested lifetime of the token in a provider
	// kubeconfig. The token is renewed after two thirds of it.
	KubeconfigTokenExpiration time.Duration
}

// ConnectionConfig configures the Connection controller, which delivers
// ServiceAccount kubeconfigs to remote providers agent servers.
//
// KCPExternalURL and KCPCABundlePath are not the operator's credential; they
// go into the delivered kubeconfig so the remote provider's cluster can reach
// and trust PM's kcp.
type ConnectionConfig struct {
	// Enabled turns the Connection controller on.
	Enabled bool

	// APIExportEndpointSliceName is the connections.providers.platform-mesh.io
	// APIExportEndpointSlice in the workspace KCP.Kubeconfig points at.
	APIExportEndpointSliceName string

	// KCPExternalURL is the publicly reachable kcp URL, without a /clusters path,
	// written into the delivered kubeconfigs. Empty means
	// Providers.KubeconfigServerURL.
	KCPExternalURL string

	// KCPCABundlePath is the path of a PEM-encoded CA bundle written into the
	// delivered kubeconfigs, so the remote provider's cluster can trust kcp.
	// Empty means kcp's root CA, from the kube-root-ca.crt ConfigMap in the
	// Connection's namespace. Set it when KCPExternalURL is served with a
	// certificate kcp's root CA does not sign.
	KCPCABundlePath string

	// ServerCADir is a directory of PEM-encoded CA bundles, such as a mounted
	// ConfigMap, trusted in addition to the system CAs when calling remote
	// providers agent servers. Empty means system CAs only. It is read once at
	// startup.
	ServerCADir string

	// AllowPrivateAddresses lets the controller connect to loopback, private
	// and link-local addresses. Set it when calls go through an egress proxy or
	// reach agent servers on private networks, and restrict destinations with
	// NetworkPolicy or at the proxy instead.
	AllowPrivateAddresses bool
}

func NewOperatorConfig() OperatorConfig {
	return OperatorConfig{
		Providers: ProvidersConfig{
			APIExportEndpointSliceName: "providers.platform-mesh.io",
			KubeconfigTokenExpiration:  time.Hour,
		},
		Connection: ConnectionConfig{
			Enabled:                    true,
			APIExportEndpointSliceName: "connections.providers.platform-mesh.io",
		},
	}
}

func (c *OperatorConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.KCP.Kubeconfig, "kcp-kubeconfig", c.KCP.Kubeconfig, "Path of the kcp kubeconfig. Its server must point at the workspace of the providers APIExportEndpointSlice")

	fs.StringVar(&c.Providers.APIExportEndpointSliceName, "providers-apiexport-endpointslice-name", c.Providers.APIExportEndpointSliceName, "Name of the providers.platform-mesh.io APIExportEndpointSlice")
	fs.StringVar(&c.Providers.KubeconfigServerURL, "provider-kubeconfig-server-url", c.Providers.KubeconfigServerURL, "External kcp front-proxy URL written into provider kubeconfigs, without a /clusters path")
	fs.DurationVar(&c.Providers.KubeconfigTokenExpiration, "provider-kubeconfig-token-expiration", c.Providers.KubeconfigTokenExpiration, "Lifetime of the token in provider kubeconfigs; it is renewed after two thirds of it")

	fs.BoolVar(&c.Connection.Enabled, "controllers-connection-enabled", c.Connection.Enabled, "Enable the Connection controller")
	fs.StringVar(&c.Connection.APIExportEndpointSliceName, "connection-apiexport-endpointslice-name", c.Connection.APIExportEndpointSliceName, "Name of the connections.providers.platform-mesh.io APIExportEndpointSlice")
	fs.StringVar(&c.Connection.KCPExternalURL, "connection-kcp-external-url", c.Connection.KCPExternalURL, "Publicly reachable kcp URL, without a /clusters path, written into the kubeconfigs delivered to remote providers; defaults to --provider-kubeconfig-server-url")
	fs.StringVar(&c.Connection.KCPCABundlePath, "connection-kcp-ca-bundle-path", c.Connection.KCPCABundlePath, "Path of a PEM-encoded kcp CA bundle written into the kubeconfigs delivered to remote providers; defaults to kcp's root CA from the kube-root-ca.crt ConfigMap in the Connection's namespace")
	fs.BoolVar(&c.Connection.AllowPrivateAddresses, "connection-allow-private-addresses", c.Connection.AllowPrivateAddresses, "Allow connecting to remote providers agent servers on loopback, private and link-local addresses. Set it when calls go through an egress proxy or reach agent servers on private networks, and restrict destinations with NetworkPolicy or at the proxy instead")
	fs.StringVar(&c.Connection.ServerCADir, "connection-server-ca-dir", c.Connection.ServerCADir, "Directory of PEM-encoded CA bundles trusted, in addition to the system CAs, when calling remote providers agent servers")
}

// Validate reports flags that are missing or out of range.
func (c *OperatorConfig) Validate() error {
	var errs []error
	if c.KCP.Kubeconfig == "" {
		errs = append(errs, errors.New("--kcp-kubeconfig is required"))
	}
	errs = append(errs, c.Providers.Validate(), c.Connection.Validate())
	return errors.Join(errs...)
}

// Validate reports Connection controller settings that are missing. Nothing
// is required while the controller is off.
func (c *ConnectionConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if c.APIExportEndpointSliceName == "" {
		return errors.New("--connection-apiexport-endpointslice-name must not be empty")
	}
	return nil
}

// Validate reports Provider controller settings that are missing or out of
// range. Unlike OperatorConfig.Validate it does not need a kubeconfig path,
// for callers that hand the operator a rest config instead.
func (c *ProvidersConfig) Validate() error {
	var errs []error
	if c.APIExportEndpointSliceName == "" {
		errs = append(errs, errors.New("--providers-apiexport-endpointslice-name must not be empty"))
	}
	if c.KubeconfigServerURL == "" {
		errs = append(errs, errors.New("--provider-kubeconfig-server-url is required"))
	}
	if c.KubeconfigTokenExpiration < 10*time.Minute {
		errs = append(errs, errors.New("--provider-kubeconfig-token-expiration must be at least 10m"))
	}
	return errors.Join(errs...)
}
