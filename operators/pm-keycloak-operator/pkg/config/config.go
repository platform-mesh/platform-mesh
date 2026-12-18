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
	"os"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"go.platform-mesh.io/pm-keycloak-operator/internal/features"

	"k8s.io/component-base/featuregate"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

const (
	// KeycloakProviderName is the multi-provider name for clusters engaged
	// through the keycloak.platform-mesh.io APIExportEndpointSlice.
	KeycloakProviderName = "keycloak"
	// CoreProviderName is the multi-provider name for clusters engaged
	// through the core.platform-mesh.io APIExportEndpointSlice (legacy Invites).
	CoreProviderName = "core"
	// SystemProviderName is the multi-provider name for clusters engaged
	// through the system.platform-mesh.io APIExportEndpointSlice (legacy IdentityProviderConfigurations).
	SystemProviderName = "system"
	// ProviderSeparator must match the multi.Provider separator the commands configure.
	ProviderSeparator = "#"
	// OrgsClusterPath is the workspace holding the organizations and their OIDC client secrets.
	OrgsClusterPath = "root:orgs"
)

type KeycloakConfig struct {
	BaseURL      string
	ClientID     string
	ClientSecret string
}

type WebhooksConfig struct {
	Enabled bool
	Port    int
	CertDir string
}

type InitializerConfig struct {
	IDPEnabled           bool
	InviteEnabled        bool
	WorkspaceAuthEnabled bool
}

type KCPConfig struct {
	Kubeconfig string
}

type IDPConfig struct {
	RealmDenyList []string

	SMTPServer  string
	SMTPPort    int
	FromAddress string

	SSL      bool
	StartTLS bool

	SMTPUser     string
	SMTPPassword string

	AdditionalRedirectURLs           []string
	AdditionalPostLogoutRedirectURLs []string
	KubectlClientRedirectURLs        []string

	AccessTokenLifespan int
	RegistrationAllowed bool
}

type APIExportEndpointSlices struct {
	KeycloakPlatformMeshIO string
	CorePlatformMeshIO     string
	SystemPlatformMeshIO   string
}

// Config struct to hold the app config
type Config struct {
	FeatureGates                     featuregate.MutableFeatureGate
	KCP                              KCPConfig
	APIExportEndpointSlices          APIExportEndpointSlices
	BaseDomain                       string
	GroupClaim                       string
	UserClaim                        string
	DevelopmentAllowUnverifiedEmails bool
	WorkspacePath                    string
	WorkspaceTypeName                string
	DomainCALookup                   bool
	HttpClientTimeoutSeconds         int
	SetDefaultPassword               bool
	DefaultPasswordPermanent         bool
	IDP                              IDPConfig
	Keycloak                         KeycloakConfig
	Initializer                      InitializerConfig
	Webhooks                         WebhooksConfig
	AdditionalAudiences              []string
	// WorkspaceAuthSettle is how long kcp is given to load the
	// WorkspaceAuthenticationConfiguration of an organization, after it was
	// written, before the organization counts as set up. Zero does not wait.
	WorkspaceAuthSettle time.Duration
}

func NewConfig() Config {
	return Config{
		FeatureGates: features.New(),
		KCP: KCPConfig{
			Kubeconfig: "/api-kubeconfig/kubeconfig",
		},
		APIExportEndpointSlices: APIExportEndpointSlices{
			KeycloakPlatformMeshIO: "keycloak.platform-mesh.io",
			CorePlatformMeshIO:     "core.platform-mesh.io",
			SystemPlatformMeshIO:   "system.platform-mesh.io",
		},
		BaseDomain:               "portal.dev.local:8443",
		GroupClaim:               "groups",
		UserClaim:                "email",
		WorkspacePath:            "root",
		WorkspaceTypeName:        "keycloak",
		HttpClientTimeoutSeconds: 30,
		WorkspaceAuthSettle:      5 * time.Second,
		IDP: IDPConfig{
			// The flags override these, but a Secret can deliver them as environment
			// variables, so the password is not in the process arguments.
			SMTPUser:                  os.Getenv("IDP_SMTP_USER"),
			SMTPPassword:              os.Getenv("IDP_SMTP_PASSWORD"),
			KubectlClientRedirectURLs: []string{"http://localhost:8000", "http://localhost:18000"},
			AccessTokenLifespan:       28800,
		},
		Keycloak: KeycloakConfig{
			ClientID:     "pm-keycloak-operator",
			ClientSecret: os.Getenv("KEYCLOAK_CLIENT_SECRET"),
		},
		Initializer: InitializerConfig{
			IDPEnabled:           true,
			InviteEnabled:        true,
			WorkspaceAuthEnabled: true,
		},
		Webhooks: WebhooksConfig{
			Port:    9443,
			CertDir: "/tmp/k8s-webhook-server/serving-certs",
		},
	}
}

func (c *Config) AddFlags(fs *pflag.FlagSet) {
	c.FeatureGates.AddFlag(fs)
	fs.StringVar(&c.KCP.Kubeconfig, "kcp-kubeconfig", c.KCP.Kubeconfig, "Set the kcp kubeconfig path")
	fs.StringVar(&c.APIExportEndpointSlices.KeycloakPlatformMeshIO, "keycloak-api-export-endpoint-slice-name", c.APIExportEndpointSlices.KeycloakPlatformMeshIO, "Set the keycloak.platform-mesh.io APIExportEndpointSlice name")
	fs.StringVar(&c.APIExportEndpointSlices.CorePlatformMeshIO, "api-export-endpoint-slice-name", c.APIExportEndpointSlices.CorePlatformMeshIO, "Set the core.platform-mesh.io APIExportEndpointSlice name (legacy Invites)")
	fs.StringVar(&c.APIExportEndpointSlices.SystemPlatformMeshIO, "system-api-export-endpoint-slice-name", c.APIExportEndpointSlices.SystemPlatformMeshIO, "Set the system.platform-mesh.io APIExportEndpointSlice name (legacy IdentityProviderConfigurations)")
	fs.StringVar(&c.BaseDomain, "base-domain", c.BaseDomain, "Set the base domain used to construct issuer URLs")
	fs.StringVar(&c.GroupClaim, "group-claim", c.GroupClaim, "Set the ID token group claim")
	fs.StringVar(&c.UserClaim, "user-claim", c.UserClaim, "Set the ID token user claim")
	fs.BoolVar(&c.DevelopmentAllowUnverifiedEmails, "development-allow-unverified-emails", c.DevelopmentAllowUnverifiedEmails, "Allow unverified emails in development mode")
	fs.StringVar(&c.WorkspacePath, "workspace-path", c.WorkspacePath, "Set the parent workspace path for created workspaces")
	fs.StringVar(&c.WorkspaceTypeName, "workspace-type-name", c.WorkspaceTypeName, "Set the workspace type name")
	fs.BoolVar(&c.DomainCALookup, "domain-ca-lookup", c.DomainCALookup, "Enable lookup of domain CA from Kubernetes secret")
	fs.IntVar(&c.HttpClientTimeoutSeconds, "http-client-timeout-seconds", c.HttpClientTimeoutSeconds, "Set HTTP client timeout in seconds")
	fs.BoolVar(&c.SetDefaultPassword, "set-default-password", c.SetDefaultPassword, "Enable setting default password for identity provider users")
	fs.BoolVar(&c.DefaultPasswordPermanent, "default-password-permanent", c.DefaultPasswordPermanent, "Keep the default password: invited users are not asked to change it at first login, which activates them right away (development only, with --set-default-password)")
	fs.StringSliceVar(&c.IDP.RealmDenyList, "idp-realm-deny-list", c.IDP.RealmDenyList, "Comma-separated list of Keycloak realms to ignore")
	fs.StringVar(&c.IDP.SMTPServer, "idp-smtp-server", c.IDP.SMTPServer, "Set Keycloak SMTP server host")
	fs.IntVar(&c.IDP.SMTPPort, "idp-smtp-port", c.IDP.SMTPPort, "Set Keycloak SMTP server port")
	fs.StringVar(&c.IDP.FromAddress, "idp-from-address", c.IDP.FromAddress, "Set SMTP from address")
	fs.BoolVar(&c.IDP.SSL, "idp-smtp-ssl", c.IDP.SSL, "Enable SMTP SSL")
	fs.BoolVar(&c.IDP.StartTLS, "idp-smtp-starttls", c.IDP.StartTLS, "Enable SMTP STARTTLS")
	// Register the SMTP credentials with an empty flag default, so the value from the
	// environment does not show in the usage text. Keep that value until a flag overrides it.
	smtpUser, smtpPassword := c.IDP.SMTPUser, c.IDP.SMTPPassword
	fs.StringVar(&c.IDP.SMTPUser, "idp-smtp-user", "", "Set SMTP username (default from env IDP_SMTP_USER)")
	fs.StringVar(&c.IDP.SMTPPassword, "idp-smtp-password", "", "Set SMTP password (default from env IDP_SMTP_PASSWORD)")
	c.IDP.SMTPUser, c.IDP.SMTPPassword = smtpUser, smtpPassword
	fs.StringSliceVar(&c.IDP.AdditionalRedirectURLs, "idp-additional-redirect-urls", c.IDP.AdditionalRedirectURLs, "Additional redirect URLs for the portal client of every organization; ${org-name} is replaced by the organization")
	fs.StringSliceVar(&c.IDP.AdditionalPostLogoutRedirectURLs, "idp-additional-post-logout-redirect-urls", c.IDP.AdditionalPostLogoutRedirectURLs, "Additional post-logout redirect URLs for the portal client of every organization; ${org-name} is replaced by the organization")
	fs.StringSliceVar(&c.IDP.KubectlClientRedirectURLs, "idp-kubectl-client-redirect-urls", c.IDP.KubectlClientRedirectURLs, "Redirect URLs for the kubectl Keycloak client")
	fs.IntVar(&c.IDP.AccessTokenLifespan, "idp-access-token-lifespan", c.IDP.AccessTokenLifespan, "Keycloak access token lifespan in seconds")
	fs.BoolVar(&c.IDP.RegistrationAllowed, "idp-registration-allowed", c.IDP.RegistrationAllowed, "Enable Keycloak self-registration")
	fs.StringVar(&c.Keycloak.BaseURL, "keycloak-base-url", c.Keycloak.BaseURL, "Set Keycloak base URL")
	fs.StringVar(&c.Keycloak.ClientID, "keycloak-client-id", c.Keycloak.ClientID, "Set Keycloak client ID")
	fs.BoolVar(&c.Initializer.IDPEnabled, "initializer-idp-enabled", c.Initializer.IDPEnabled, "Enable IDP initialization")
	fs.BoolVar(&c.Initializer.InviteEnabled, "initializer-invite-enabled", c.Initializer.InviteEnabled, "Enable invite initialization")
	fs.BoolVar(&c.Initializer.WorkspaceAuthEnabled, "initializer-workspace-auth-enabled", c.Initializer.WorkspaceAuthEnabled, "Enable workspace auth initialization")
	fs.DurationVar(&c.WorkspaceAuthSettle, "workspace-auth-settle", c.WorkspaceAuthSettle, "How long kcp is given to load the authentication configuration of an organization before the organization counts as set up; kcp answers its tokens with 401 until then. 0 does not wait")
	fs.StringSliceVar(&c.AdditionalAudiences, "additional-audiences", c.AdditionalAudiences, "Additional audiences to trust in workspace JWT authentication configurations")
	fs.BoolVar(&c.Webhooks.Enabled, "webhooks-enabled", c.Webhooks.Enabled, "Enable validating webhooks")
	fs.IntVar(&c.Webhooks.Port, "webhooks-port", c.Webhooks.Port, "Set webhook server port")
	fs.StringVar(&c.Webhooks.CertDir, "webhooks-cert-dir", c.Webhooks.CertDir, "Set webhook certificate directory")
}

func (c Config) InitializerName() string {
	return c.WorkspacePath + ":" + c.WorkspaceTypeName
}

func (c Config) TerminatorName() string {
	return c.WorkspacePath + ":" + c.WorkspaceTypeName
}

// FeatureEnabled reports whether a feature gate is on.
// A Config built without NewConfig has every gate at its default.
func (c Config) FeatureEnabled(feature featuregate.Feature) bool {
	if c.FeatureGates == nil {
		return features.New().Enabled(feature)
	}
	return c.FeatureGates.Enabled(feature)
}

// MultiProviderName returns a cluster name with provider prefix and separator for multi provider.
// The multi.Provider prefixes cluster names as "providerName#clusterName".
func MultiProviderName(providerName, clusterName string) multicluster.ClusterName {
	return multicluster.ClusterName(providerName + ProviderSeparator + clusterName)
}

// ProviderClusterName returns the logical cluster an engaged cluster name
// refers to, as seen through another named provider.
func ProviderClusterName(providerName string, engaged multicluster.ClusterName) multicluster.ClusterName {
	return MultiProviderName(providerName, LogicalClusterName(engaged))
}

// LogicalClusterName strips the provider prefix off an engaged cluster name.
func LogicalClusterName(engaged multicluster.ClusterName) string {
	_, cluster, found := strings.Cut(string(engaged), ProviderSeparator)
	if !found {
		return string(engaged)
	}
	return cluster
}
