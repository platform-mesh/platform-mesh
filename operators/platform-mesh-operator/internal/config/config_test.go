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

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestNewOperatorConfig(t *testing.T) {
	cfg := NewOperatorConfig()

	assert.Equal(t, "platform-mesh-system", cfg.KCP.Namespace)
	assert.Equal(t, "fluxcd", cfg.Infra.DeploymentTechnology)

	assert.Equal(t, "root", cfg.KCP.RootShardName)
	assert.Equal(t, "frontproxy", cfg.KCP.FrontProxyName)
	assert.Equal(t, "8443", cfg.KCP.FrontProxyPort)
	assert.Equal(t, "kcp-cluster-admin-client-cert", cfg.KCP.ClusterAdminSecretName)

	assert.True(t, cfg.Subroutines.Deployment.Enabled)
	assert.Equal(t, "kcp-webhook-secret", cfg.Subroutines.Deployment.AuthorizationWebhookSecretName)
	assert.Equal(t, "pm-openfga-authz-webhook-cert", cfg.Subroutines.Deployment.AuthorizationWebhookSecretCAName)
	assert.True(t, cfg.Subroutines.Deployment.EnableIstio)

	assert.True(t, cfg.Subroutines.KcpSetup.Enabled)
	assert.Equal(t, "domain-certificate", cfg.Subroutines.KcpSetup.DomainCertificateCASecretName)
	assert.Equal(t, "ca.crt", cfg.Subroutines.KcpSetup.DomainCertificateCASecretKey)

	assert.True(t, cfg.Subroutines.ProviderSecret.Enabled)
	assert.False(t, cfg.Subroutines.FeatureToggles.Enabled)
	assert.True(t, cfg.Subroutines.Wait.Enabled)

	assert.Equal(t, "providers.platform-mesh.io", cfg.Providers.ProvidersAPIExportEndpointSliceName)
	assert.Equal(t, "root:platform-mesh-system", cfg.Providers.ProvidersAPIExportEndpointSliceWorkspace)
	assert.True(t, cfg.Subroutines.Provider.Workspace.Enabled)
	assert.True(t, cfg.Subroutines.Provider.Kubeconfig.Enabled)

	assert.Equal(t, "email", cfg.IDP.UserClaim)
}

func TestOperatorConfigAddFlags(t *testing.T) {
	cfg := NewOperatorConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	err := fs.Parse([]string{
		"--deployment-technology=argocd",
		"--kcp-url=https://kcp.example.local",
		"--kcp-namespace=custom-ns",
		"--kcp-root-shard-name=custom-root",
		"--kcp-front-proxy-name=custom-proxy",
		"--kcp-front-proxy-port=7443",
		"--kcp-cluster-admin-secret-name=custom-admin-secret",
		"--idp-registration-allowed=true",
		"--idp-welcome-additional-redirect-uris=https://extra.example.com/callback,https://other.example.com/callback",
		"--idp-welcome-additional-post-logout-redirect-uris=https://extra.example.com/logout",
		"--user-claim=sub",
		"--subroutines-deployment-enabled=false",
		"--authorization-webhook-secret-name=authz-secret",
		"--authorization-webhook-secret-ca-name=authz-ca",
		"--subroutines-deployment-enable-istio=false",
		"--subroutines-kcp-setup-enabled=false",
		"--domain-certificate-ca-secret-name=domain-ca",
		"--domain-certificate-ca-secret-key=ca.crt",
		"--subroutines-provider-secret-enabled=false",
		"--subroutines-feature-toggles-enabled=true",
		"--subroutines-wait-enabled=false",
	})

	assert.NoError(t, err)
	assert.Equal(t, "argocd", cfg.Infra.DeploymentTechnology)
	assert.Equal(t, "https://kcp.example.local", cfg.KCP.Url)
	assert.Equal(t, "custom-ns", cfg.KCP.Namespace)
	assert.Equal(t, "custom-root", cfg.KCP.RootShardName)
	assert.Equal(t, "custom-proxy", cfg.KCP.FrontProxyName)
	assert.Equal(t, "7443", cfg.KCP.FrontProxyPort)
	assert.Equal(t, "custom-admin-secret", cfg.KCP.ClusterAdminSecretName)
	assert.True(t, cfg.IDP.RegistrationAllowed)
	assert.Equal(t, []string{"https://extra.example.com/callback", "https://other.example.com/callback"}, cfg.IDP.WelcomeAdditionalRedirectUris)
	assert.Equal(t, []string{"https://extra.example.com/logout"}, cfg.IDP.WelcomeAdditionalPostLogoutRedirectUris)
	assert.Equal(t, "sub", cfg.IDP.UserClaim)

	assert.False(t, cfg.Subroutines.Deployment.Enabled)
	assert.Equal(t, "authz-secret", cfg.Subroutines.Deployment.AuthorizationWebhookSecretName)
	assert.Equal(t, "authz-ca", cfg.Subroutines.Deployment.AuthorizationWebhookSecretCAName)
	assert.False(t, cfg.Subroutines.Deployment.EnableIstio)

	assert.False(t, cfg.Subroutines.KcpSetup.Enabled)
	assert.Equal(t, "domain-ca", cfg.Subroutines.KcpSetup.DomainCertificateCASecretName)
	assert.Equal(t, "ca.crt", cfg.Subroutines.KcpSetup.DomainCertificateCASecretKey)

	assert.False(t, cfg.Subroutines.ProviderSecret.Enabled)
	assert.True(t, cfg.Subroutines.FeatureToggles.Enabled)
	assert.False(t, cfg.Subroutines.Wait.Enabled)
}

func TestOperatorConfigAddFlagsProviders(t *testing.T) {
	cfg := NewOperatorConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	err := fs.Parse([]string{
		"--providers-apiexport-endpointslice-name=custom.providers.io",
		"--providers-apiexport-endpointslice-workspace=root:custom-ws",
	})

	assert.NoError(t, err)
	assert.Equal(t, "custom.providers.io", cfg.Providers.ProvidersAPIExportEndpointSliceName)
	assert.Equal(t, "root:custom-ws", cfg.Providers.ProvidersAPIExportEndpointSliceWorkspace)
}

func TestOperatorConfigManagedProviderController(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		expect bool
	}{
		{name: "enabled by default when no flag is passed", args: nil, expect: true},
		{name: "is switched off via the flag", args: []string{"--controllers-managed-provider-enabled=false"}, expect: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewOperatorConfig()
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			cfg.AddFlags(fs)

			err := fs.Parse(tc.args)

			assert.NoError(t, err)
			assert.Equal(t, tc.expect, cfg.Controllers.ManagedProvider.Enabled, "ManagedProvider controller enabled")
		})
	}
}

func TestOperatorConfigProviderController(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		expect bool
	}{
		{name: "enabled by default when no flag is passed", args: nil, expect: true},
		{name: "is switched off via the flag", args: []string{"--controllers-provider-enabled=false"}, expect: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := NewOperatorConfig()
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			cfg.AddFlags(fs)

			err := fs.Parse(tc.args)

			assert.NoError(t, err)
			assert.Equal(t, tc.expect, cfg.Controllers.Provider.Enabled, "Provider controller enabled")
		})
	}
}

func TestOperatorConfigIgnoredResourcesFlag(t *testing.T) {
	cfg := NewOperatorConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	err := fs.Parse([]string{
		"--subroutines-deployment-ignored-resources=path=root:orgs,group=openfga.platform-mesh.io,kind=Store,name=orgs",
		"--subroutines-deployment-ignored-resources=kind=APIExport",
	})
	assert.NoError(t, err)

	// Each flag value is one entry; its commas separate fields, not entries.
	assert.Equal(t, []IgnoredResource{
		{GroupVersionKind: schema.GroupVersionKind{Group: "openfga.platform-mesh.io", Kind: "Store"}, Path: "root:orgs", Name: "orgs"},
		{GroupVersionKind: schema.GroupVersionKind{Kind: "APIExport"}},
	}, cfg.Subroutines.Deployment.IgnoredResources)
}

func TestOperatorConfigIgnoredResourcesFlagUnset(t *testing.T) {
	cfg := NewOperatorConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)
	assert.NoError(t, fs.Parse(nil))
	assert.Empty(t, cfg.Subroutines.Deployment.IgnoredResources)
}

func TestOperatorConfigIgnoredResourcesFlagString(t *testing.T) {
	cfg := NewOperatorConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	assert.NoError(t, fs.Parse([]string{
		"--subroutines-deployment-ignored-resources= kind = Store , path=root:orgs",
		"--subroutines-deployment-ignored-resources=version=v1alpha1",
	}))

	flag := fs.Lookup("subroutines-deployment-ignored-resources")
	assert.Equal(t, "resourceSelector", flag.Value.Type())
	assert.Equal(t, "path=root:orgs,kind=Store; version=v1alpha1", flag.Value.String())
}

func TestOperatorConfigIgnoredResourcesFlagInvalid(t *testing.T) {
	tests := []struct {
		name  string
		value string
		err   string
	}{
		{name: "empty", value: "", err: "want key=value"},
		{name: "whitespace", value: "  ", err: "want key=value"},
		{name: "unknown field", value: "knd=Store", err: `unknown field "knd"`},
		{name: "typo next to a valid field", value: "path=root:orgs,knd=Store", err: `unknown field "knd"`},
		{name: "missing value", value: "path=root:orgs,kind=", err: "want key=value"},
		{name: "missing equals", value: "path=root:orgs,Store", err: "want key=value"},
		{name: "empty field", value: "path=root:orgs,,kind=Store", err: "want key=value"},
		{name: "repeated field", value: "kind=Store,kind=APIExport", err: `field "kind" repeated`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := NewOperatorConfig()
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			cfg.AddFlags(fs)

			err := fs.Parse([]string{
				"--subroutines-deployment-ignored-resources=kind=APIExport",
				"--subroutines-deployment-ignored-resources=" + tt.value,
			})
			assert.ErrorContains(t, err, tt.err)
			// The earlier valid entry stays; the invalid one adds nothing.
			assert.Equal(t, []IgnoredResource{
				{GroupVersionKind: schema.GroupVersionKind{Kind: "APIExport"}},
			}, cfg.Subroutines.Deployment.IgnoredResources)
		})
	}
}
