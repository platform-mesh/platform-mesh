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
	KCP       KCPConfig
	Providers ProvidersConfig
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

func NewOperatorConfig() OperatorConfig {
	return OperatorConfig{
		Providers: ProvidersConfig{
			APIExportEndpointSliceName: "providers.platform-mesh.io",
			KubeconfigTokenExpiration:  time.Hour,
		},
	}
}

func (c *OperatorConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.KCP.Kubeconfig, "kcp-kubeconfig", c.KCP.Kubeconfig, "Path of the kcp kubeconfig. Its server must point at the workspace of the providers APIExportEndpointSlice")

	fs.StringVar(&c.Providers.APIExportEndpointSliceName, "providers-apiexport-endpointslice-name", c.Providers.APIExportEndpointSliceName, "Name of the providers.platform-mesh.io APIExportEndpointSlice")
	fs.StringVar(&c.Providers.KubeconfigServerURL, "provider-kubeconfig-server-url", c.Providers.KubeconfigServerURL, "External kcp front-proxy URL written into provider kubeconfigs, without a /clusters path")
	fs.DurationVar(&c.Providers.KubeconfigTokenExpiration, "provider-kubeconfig-token-expiration", c.Providers.KubeconfigTokenExpiration, "Lifetime of the token in provider kubeconfigs; it is renewed after two thirds of it")
}

// Validate reports flags that are missing or out of range.
func (c *OperatorConfig) Validate() error {
	var errs []error
	if c.KCP.Kubeconfig == "" {
		errs = append(errs, errors.New("--kcp-kubeconfig is required"))
	}
	errs = append(errs, c.Providers.Validate())
	return errors.Join(errs...)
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
