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
	"fmt"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

type InfraConfig struct {
	DeploymentTechnology string
}

func (c InfraConfig) GetDeploymentTechnology() string {
	if strings.EqualFold(c.DeploymentTechnology, "argocd") {
		return "argocd"
	}
	return "fluxcd"
}

type KCPConfig struct {
	Url                    string
	Namespace              string
	RootShardName          string
	FrontProxyName         string
	FrontProxyPort         string
	ClusterAdminSecretName string
}

// ExposureConfig holds operator-level networking settings for chart runtime inputs
// and legacy template variables.
type ExposureConfig struct {
	// GatewayName is the existing Gateway the ListenerSet of the infra chart attaches to.
	GatewayName string
	// GatewayNamespace is the namespace of that Gateway. Empty means the namespace of the ListenerSet.
	GatewayNamespace string
	// GatewayServiceClusterIP is the ClusterIP of the gateway controller Service. It anchors the
	// legacy template variables. Kind host aliases use the gateway IP rendered from service values.
	GatewayServiceClusterIP string
}

type IDPConfig struct {
	RegistrationAllowed                     bool
	WelcomeAdditionalRedirectUris           []string
	WelcomeAdditionalPostLogoutRedirectUris []string
	UserClaim                               string
}

type DeploymentSubroutineConfig struct {
	Enabled                          bool
	AuthorizationWebhookSecretName   string
	AuthorizationWebhookSecretCAName string
	EnableIstio                      bool
	IgnoredResources                 []IgnoredResource
}

// IgnoredResource identifies a KCP resource the operator should not apply.
// All fields are optional; an empty string matches any value for that field.
// Path is the KCP workspace path (e.g. "root:platform-mesh-system").
type IgnoredResource struct {
	schema.GroupVersionKind
	Path string
	Name string
}

type KcpSetupSubroutineConfig struct {
	Enabled bool
	// ComponentsInit leaves the objects the components own in root:platform-mesh-system to the components (their
	// init containers): the operator applies the workspaces and the wiring only and hands every component the
	// kubeconfig of an identity that is admin of that workspace and of nothing else.
	ComponentsInit                bool
	DomainCertificateCASecretName string
	DomainCertificateCASecretKey  string
}

type ProviderSecretSubroutineConfig struct {
	Enabled bool
}

type FeatureTogglesSubroutineConfig struct {
	Enabled bool
}

type WaitSubroutineConfig struct {
	Enabled bool
}

type RemoteClusterConfig struct {
	Kubeconfig      string
	InfraSecretName string
	InfraSecretKey  string
}

func (r *RemoteClusterConfig) IsEnabled() bool {
	return r.Kubeconfig != ""
}

type ManagedProviderSubroutineConfig struct {
	Enabled bool
}

type ProviderSubroutineConfig struct {
	Enabled bool
}

type ManagedProviderSubroutinesConfig struct {
	WaitPlatformMesh ManagedProviderSubroutineConfig
	ProviderResource ManagedProviderSubroutineConfig
	WaitProvider     ManagedProviderSubroutineConfig
	KubeconfigCopy   ManagedProviderSubroutineConfig
	Deploy           ManagedProviderSubroutineConfig
}

type SubroutinesConfig struct {
	Deployment      DeploymentSubroutineConfig
	KcpSetup        KcpSetupSubroutineConfig
	ProviderSecret  ProviderSecretSubroutineConfig
	FeatureToggles  FeatureTogglesSubroutineConfig
	Wait            WaitSubroutineConfig
	ManagedProvider ManagedProviderSubroutinesConfig
	Provider        ProviderSubroutinesConfig
}

type ControllerConfig struct {
	Enabled bool
}

type ControllersConfig struct {
	Provider ControllerConfig
}

// OperatorConfig struct to hold the app config
type OperatorConfig struct {
	Infra         InfraConfig
	KCP           KCPConfig
	Exposure      ExposureConfig
	IDP           IDPConfig
	Controllers   ControllersConfig
	Subroutines   SubroutinesConfig
	RemoteRuntime RemoteClusterConfig
	RemoteInfra   RemoteClusterConfig
	Providers     ProvidersConfig
}

func NewOperatorConfig() OperatorConfig {
	return OperatorConfig{
		Infra: InfraConfig{DeploymentTechnology: "fluxcd"},
		KCP: KCPConfig{
			Namespace:              "platform-mesh-system",
			RootShardName:          "root",
			FrontProxyName:         "frontproxy",
			FrontProxyPort:         "8443",
			ClusterAdminSecretName: "kcp-cluster-admin-client-cert",
		},
		Exposure: ExposureConfig{
			// The Gateway of the Traefik that platform-mesh-prerequisites bundles.
			GatewayName: "traefik-gateway",
			// Default for a standard kind cluster service CIDR.
			GatewayServiceClusterIP: "10.96.188.4",
		},
		IDP: IDPConfig{
			UserClaim: "email",
		},
		Providers: NewProvidersConfig(),
		Controllers: ControllersConfig{
			// provider-operator reconciles Providers; it is installed as a service.
			Provider: ControllerConfig{Enabled: false},
		},
		Subroutines: SubroutinesConfig{
			Deployment: DeploymentSubroutineConfig{
				Enabled:                          true,
				AuthorizationWebhookSecretName:   "kcp-webhook-secret",
				AuthorizationWebhookSecretCAName: "pm-openfga-authz-webhook-cert",
				EnableIstio:                      true,
			},
			KcpSetup: KcpSetupSubroutineConfig{
				Enabled:                       true,
				DomainCertificateCASecretName: "domain-certificate",
				DomainCertificateCASecretKey:  "ca.crt",
			},
			ProviderSecret: ProviderSecretSubroutineConfig{
				Enabled: true,
			},
			FeatureToggles: FeatureTogglesSubroutineConfig{
				Enabled: false,
			},
			Wait: WaitSubroutineConfig{
				Enabled: true,
			},
			ManagedProvider: ManagedProviderSubroutinesConfig{
				WaitPlatformMesh: ManagedProviderSubroutineConfig{Enabled: true},
				ProviderResource: ManagedProviderSubroutineConfig{Enabled: true},
				WaitProvider:     ManagedProviderSubroutineConfig{Enabled: true},
				KubeconfigCopy:   ManagedProviderSubroutineConfig{Enabled: true},
				Deploy:           ManagedProviderSubroutineConfig{Enabled: true},
			},
			Provider: ProviderSubroutinesConfig{
				Workspace:  ProviderSubroutineConfig{Enabled: true},
				Kubeconfig: ProviderSubroutineConfig{Enabled: true},

				KubeconfigTokenExpiration: time.Hour,
			},
		},
	}
}

func (c *OperatorConfig) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.Infra.DeploymentTechnology, "deployment-technology", c.Infra.DeploymentTechnology, "Deployment technology: fluxcd or argocd")

	fs.StringVar(&c.KCP.Url, "kcp-url", c.KCP.Url, "Set KCP URL")
	fs.StringVar(&c.KCP.Namespace, "kcp-namespace", c.KCP.Namespace, "Set KCP namespace")
	fs.StringVar(&c.KCP.RootShardName, "kcp-root-shard-name", c.KCP.RootShardName, "Set KCP root shard name")
	fs.StringVar(&c.KCP.FrontProxyName, "kcp-front-proxy-name", c.KCP.FrontProxyName, "Set KCP front-proxy name")
	fs.StringVar(&c.KCP.FrontProxyPort, "kcp-front-proxy-port", c.KCP.FrontProxyPort, "Set KCP front-proxy port")
	fs.StringVar(&c.KCP.ClusterAdminSecretName, "kcp-cluster-admin-secret-name", c.KCP.ClusterAdminSecretName, "Set cluster-admin secret name")

	fs.StringVar(&c.Exposure.GatewayServiceClusterIP, "gateway-service-cluster-ip", c.Exposure.GatewayServiceClusterIP, "Set the gateway controller Service ClusterIP for legacy template variables")
	fs.StringVar(&c.Exposure.GatewayName, "gateway-name", c.Exposure.GatewayName, "Set the name of the existing Gateway the ListenerSet of the infra chart attaches to")
	fs.StringVar(&c.Exposure.GatewayNamespace, "gateway-namespace", c.Exposure.GatewayNamespace, "Set the namespace of that Gateway; empty means the namespace of the ListenerSet")

	fs.BoolVar(&c.IDP.RegistrationAllowed, "idp-registration-allowed", c.IDP.RegistrationAllowed, "Allow IDP registration")
	fs.StringSliceVar(&c.IDP.WelcomeAdditionalRedirectUris, "idp-welcome-additional-redirect-uris", c.IDP.WelcomeAdditionalRedirectUris, "Additional redirect URIs for the welcome client (comma-separated)")
	fs.StringSliceVar(&c.IDP.WelcomeAdditionalPostLogoutRedirectUris, "idp-welcome-additional-post-logout-redirect-uris", c.IDP.WelcomeAdditionalPostLogoutRedirectUris, "Additional post-logout redirect URIs for the welcome client (comma-separated)")
	fs.StringVar(&c.IDP.UserClaim, "user-claim", c.IDP.UserClaim, "Set the ID token user claim for workspace authentication")

	fs.BoolVar(&c.Controllers.Provider.Enabled, "controllers-provider-enabled", c.Controllers.Provider.Enabled, "Run the legacy Provider controller and its providers APIExport engagement instead of provider-operator; leave it off while provider-operator runs")

	fs.BoolVar(&c.Subroutines.Deployment.Enabled, "subroutines-deployment-enabled", c.Subroutines.Deployment.Enabled, "Enable deployment subroutine")
	fs.StringVar(&c.Subroutines.Deployment.AuthorizationWebhookSecretName, "authorization-webhook-secret-name", c.Subroutines.Deployment.AuthorizationWebhookSecretName, "Authorization webhook secret name")
	fs.StringVar(&c.Subroutines.Deployment.AuthorizationWebhookSecretCAName, "authorization-webhook-secret-ca-name", c.Subroutines.Deployment.AuthorizationWebhookSecretCAName, "Authorization webhook CA secret name")
	fs.BoolVar(&c.Subroutines.Deployment.EnableIstio, "subroutines-deployment-enable-istio", c.Subroutines.Deployment.EnableIstio, "Enable Istio integration in deployment subroutine")

	fs.Var(&ignoredResourcesValue{target: &c.Subroutines.Deployment.IgnoredResources},
		"subroutines-deployment-ignored-resources",
		"A resource the operator will not apply, as path=<p>,group=<g>,version=<v>,kind=<k>,name=<n> (set at least one field; an unset field matches any value). Repeat the flag for more resources.")

	fs.BoolVar(&c.Subroutines.KcpSetup.Enabled, "subroutines-kcp-setup-enabled", c.Subroutines.KcpSetup.Enabled, "Enable KCP setup subroutine")
	fs.BoolVar(&c.Subroutines.KcpSetup.ComponentsInit, "subroutines-kcp-setup-components-init", c.Subroutines.KcpSetup.ComponentsInit, "Let the components install their own objects into kcp (their init containers): the operator then applies the workspaces and the wiring only and writes each component's <component>-kubeconfig Secret for a ServiceAccount <component>-operator that is admin of root:platform-mesh-system and of nothing else, instead of handing out kcp admin")
	fs.StringVar(&c.Subroutines.KcpSetup.DomainCertificateCASecretName, "domain-certificate-ca-secret-name", c.Subroutines.KcpSetup.DomainCertificateCASecretName, "Domain certificate secret name")
	fs.StringVar(&c.Subroutines.KcpSetup.DomainCertificateCASecretKey, "domain-certificate-ca-secret-key", c.Subroutines.KcpSetup.DomainCertificateCASecretKey, "Domain certificate secret key")

	fs.BoolVar(&c.Subroutines.ProviderSecret.Enabled, "subroutines-provider-secret-enabled", c.Subroutines.ProviderSecret.Enabled, "Enable provider secret subroutine")
	fs.BoolVar(&c.Subroutines.FeatureToggles.Enabled, "subroutines-feature-toggles-enabled", c.Subroutines.FeatureToggles.Enabled, "Enable feature toggles subroutine")
	fs.BoolVar(&c.Subroutines.Wait.Enabled, "subroutines-wait-enabled", c.Subroutines.Wait.Enabled, "Enable wait subroutine")
	fs.BoolVar(&c.Subroutines.ManagedProvider.WaitPlatformMesh.Enabled, "subroutines-managed-provider-wait-platform-mesh-enabled", c.Subroutines.ManagedProvider.WaitPlatformMesh.Enabled, "Enable ManagedProvider wait-platform-mesh subroutine")
	fs.BoolVar(&c.Subroutines.ManagedProvider.ProviderResource.Enabled, "subroutines-managed-provider-resource-enabled", c.Subroutines.ManagedProvider.ProviderResource.Enabled, "Enable ManagedProvider provider-resource subroutine")
	fs.BoolVar(&c.Subroutines.ManagedProvider.WaitProvider.Enabled, "subroutines-managed-provider-wait-enabled", c.Subroutines.ManagedProvider.WaitProvider.Enabled, "Enable ManagedProvider wait-provider subroutine")
	fs.BoolVar(&c.Subroutines.ManagedProvider.KubeconfigCopy.Enabled, "subroutines-managed-provider-kubeconfig-enabled", c.Subroutines.ManagedProvider.KubeconfigCopy.Enabled, "Enable ManagedProvider kubeconfig-copy subroutine")
	fs.BoolVar(&c.Subroutines.ManagedProvider.Deploy.Enabled, "subroutines-managed-provider-deploy-enabled", c.Subroutines.ManagedProvider.Deploy.Enabled, "Enable ManagedProvider deploy subroutine")
	fs.BoolVar(&c.Subroutines.Provider.Workspace.Enabled, "subroutines-providers-workspace-enabled", c.Subroutines.Provider.Workspace.Enabled, "Enable Provider workspace subroutine")
	fs.BoolVar(&c.Subroutines.Provider.Kubeconfig.Enabled, "subroutines-providers-kubeconfig-enabled", c.Subroutines.Provider.Kubeconfig.Enabled, "Enable Provider scoped-kubeconfig subroutine")
	fs.DurationVar(&c.Subroutines.Provider.KubeconfigTokenExpiration, "subroutines-providers-kubeconfig-token-expiration", c.Subroutines.Provider.KubeconfigTokenExpiration, "Lifetime of the token in the Provider kubeconfig; it is renewed after two thirds of it")

	fs.StringVar(&c.Providers.ProvidersAPIExportEndpointSliceName, "providers-apiexport-endpointslice-name", c.Providers.ProvidersAPIExportEndpointSliceName, "Set name of the Providers APIExport endpoint slice to use")
	fs.StringVar(&c.Providers.ProvidersAPIExportEndpointSliceWorkspace, "providers-apiexport-endpointslice-workspace", c.Providers.ProvidersAPIExportEndpointSliceWorkspace, "Set workspace of the Providers APIExport endpoint slice to use")

	fs.StringVar(&c.RemoteRuntime.Kubeconfig, "remote-runtime-kubeconfig", c.RemoteRuntime.Kubeconfig, "Kubeconfig for remote runtime cluster")
	fs.StringVar(&c.RemoteRuntime.InfraSecretName, "remote-runtime-infra-secret-name", c.RemoteRuntime.InfraSecretName, "Secret name for remote runtime infra kubeconfig")
	fs.StringVar(&c.RemoteRuntime.InfraSecretKey, "remote-runtime-infra-secret-key", c.RemoteRuntime.InfraSecretKey, "Secret key for remote runtime infra kubeconfig")

	fs.StringVar(&c.RemoteInfra.Kubeconfig, "remote-infra-kubeconfig", c.RemoteInfra.Kubeconfig, "Kubeconfig for remote infra cluster")
}

type ProviderSubroutinesConfig struct {
	Workspace  ProviderSubroutineConfig
	Kubeconfig ProviderSubroutineConfig

	KubeconfigTokenExpiration time.Duration
}

type ProvidersConfig struct {
	ProvidersAPIExportEndpointSliceName      string
	ProvidersAPIExportEndpointSliceWorkspace string
}

func NewProvidersConfig() ProvidersConfig {
	return ProvidersConfig{
		ProvidersAPIExportEndpointSliceName:      "providers.platform-mesh.io",
		ProvidersAPIExportEndpointSliceWorkspace: "root:platform-mesh-system",
	}
}

// ignoredResourcesValue parses each flag value into one IgnoredResource as the flag
// is set. The commas of a value separate its fields, so a value is never split into
// several entries that would each match more resources.
type ignoredResourcesValue struct {
	target *[]IgnoredResource
}

func (v *ignoredResourcesValue) String() string {
	if v.target == nil {
		return ""
	}
	entries := make([]string, 0, len(*v.target))
	for _, ir := range *v.target {
		entries = append(entries, ir.String())
	}
	return strings.Join(entries, "; ")
}

func (v *ignoredResourcesValue) Set(value string) error {
	ir, err := parseIgnoredResource(value)
	if err != nil {
		return err
	}
	*v.target = append(*v.target, ir)
	return nil
}

func (v *ignoredResourcesValue) Type() string { return "resourceSelector" }

// String renders the entry in the flag format, with the set fields only.
func (ir IgnoredResource) String() string {
	fields := []struct{ key, value string }{
		{"path", ir.Path}, {"group", ir.Group}, {"version", ir.Version}, {"kind", ir.Kind}, {"name", ir.Name},
	}
	parts := make([]string, 0, len(fields))
	for _, f := range fields {
		if f.value != "" {
			parts = append(parts, f.key+"="+f.value)
		}
	}
	return strings.Join(parts, ",")
}

// parseIgnoredResource parses one "path=<p>,group=<g>,version=<v>,kind=<k>,name=<n>"
// value. An empty field matches any value, so a value must set at least one field,
// and a malformed, unknown, empty or repeated field is an error: a typo must not
// widen the entry until it matches every resource.
func parseIgnoredResource(value string) (IgnoredResource, error) {
	var ir IgnoredResource
	seen := map[string]bool{}
	for _, part := range strings.Split(value, ",") {
		key, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || key == "" || val == "" {
			return IgnoredResource{}, fmt.Errorf("invalid field %q in %q: want key=value", part, value)
		}
		if seen[key] {
			return IgnoredResource{}, fmt.Errorf("field %q repeated in %q", key, value)
		}
		seen[key] = true
		switch key {
		case "path":
			ir.Path = val
		case "group":
			ir.Group = val
		case "version":
			ir.Version = val
		case "kind":
			ir.Kind = val
		case "name":
			ir.Name = val
		default:
			return IgnoredResource{}, fmt.Errorf("unknown field %q in %q: want path, group, version, kind or name", key, value)
		}
	}
	return ir, nil
}
