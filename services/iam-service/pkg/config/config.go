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
	"time"

	"github.com/spf13/pflag"
)

type IDMConfig struct {
	// Provider selects the identity provider integration: "keycloak", "none", or "scim".
	Provider        string
	ExcludedTenants []string
}

type CORSConfig struct {
	// AllowedOrigins are the origins that may call the service cross-origin.
	// An entry may contain "*" as a wildcard. Empty disables CORS handling.
	AllowedOrigins []string
}

type OpenFGAConfig struct {
	GRPCAddr      string
	StoreCacheTTL time.Duration
}

type JWTConfig struct {
	UserIDClaim    string
	UsernamePrefix string
}

type SCIMCacheConfig struct {
	Enabled bool
	TTL     time.Duration
}

type SCIMConfig struct {
	BaseURL             string
	BearerToken         string
	BearerTokenFile     string
	CAFile              string
	EmailFilterTemplate string
	PageSize            int
	Timeout             time.Duration
	Cache               SCIMCacheConfig
}

type KeycloakCacheConfig struct {
	Enabled bool
	TTL     time.Duration
}

type KeycloakConfig struct {
	BaseURL      string
	ClientID     string
	ClientSecret string
	PageSize     int
	Cache        KeycloakCacheConfig
}

type PaginationConfig struct {
	DefaultLimit int
	DefaultPage  int
}

type SortingConfig struct {
	DefaultField     string
	DefaultDirection string
}

type RolesConfig struct {
	FilePath                        string
	UseProviderPermissionsRetriever bool
}

type ServiceConfig struct {
	Port int
	// ListenAddress is the address (host:port) the HTTP server binds to. If
	// empty the server binds to Port on all interfaces.
	ListenAddress string
	// KCPWorkspace is the workspace the component runs against in kcp: the rest
	// config, and with it the APIExportEndpointSlices and the local manager
	// client, is pointed at it. Empty keeps the workspace of the kubeconfig.
	KCPWorkspace string
	CORS         CORSConfig
	OpenFGA      OpenFGAConfig
	JWT          JWTConfig
	IDM          IDMConfig
	Keycloak     KeycloakConfig
	SCIM         SCIMConfig
	Pagination   PaginationConfig
	Sorting      SortingConfig
	Roles        RolesConfig
}

func NewServiceConfig() *ServiceConfig {
	return &ServiceConfig{
		Port: 8080,
		OpenFGA: OpenFGAConfig{
			GRPCAddr:      "openfga:8081",
			StoreCacheTTL: 5 * time.Minute,
		},
		JWT: JWTConfig{
			UserIDClaim: "sub",
		},
		IDM: IDMConfig{
			Provider:        "keycloak",
			ExcludedTenants: []string{"welcome"},
		},
		Keycloak: KeycloakConfig{
			BaseURL:      "https://portal.dev.local:8443/keycloak",
			ClientID:     "iam",
			ClientSecret: os.Getenv("KEYCLOAK_CLIENT_SECRET"),
			PageSize:     100,
			Cache: KeycloakCacheConfig{
				Enabled: true,
				TTL:     time.Hour,
			},
		},
		SCIM: SCIMConfig{
			BearerToken:         os.Getenv("SCIM_BEARER_TOKEN"),
			EmailFilterTemplate: `emails.value eq "%s"`,
			PageSize:            100,
			Timeout:             10 * time.Second,
			Cache: SCIMCacheConfig{
				Enabled: true,
				TTL:     time.Hour,
			},
		},
		Pagination: PaginationConfig{
			DefaultLimit: 10,
			DefaultPage:  1,
		},
		Sorting: SortingConfig{
			DefaultField:     "LastName",
			DefaultDirection: "ASC",
		},
		Roles: RolesConfig{
			FilePath: "input/roles.yaml",
		},
	}
}

func (c *ServiceConfig) AddFlags(fs *pflag.FlagSet) {
	fs.IntVar(&c.Port, "port", c.Port, "Set the service port")
	fs.StringVar(&c.ListenAddress, "listen-address", c.ListenAddress, "Set the address (host:port) the service binds to, overrides --port")
	fs.StringVar(&c.KCPWorkspace, "kcp-workspace", c.KCPWorkspace, "Workspace the component runs against in kcp, replacing the path of the kubeconfig; empty keeps the workspace the kubeconfig points at")
	fs.StringSliceVar(&c.CORS.AllowedOrigins, "cors-allowed-origins", c.CORS.AllowedOrigins, "Set the origins that may call the service cross-origin, \"*\" is a wildcard, empty disables CORS handling")

	fs.StringVar(&c.OpenFGA.GRPCAddr, "openfga-grpc-addr", c.OpenFGA.GRPCAddr, "Set OpenFGA gRPC address")
	fs.DurationVar(&c.OpenFGA.StoreCacheTTL, "openfga-store-cache-ttl", c.OpenFGA.StoreCacheTTL, "Set OpenFGA store cache TTL")

	fs.StringVar(&c.JWT.UserIDClaim, "jwt-user-id-claim", c.JWT.UserIDClaim, "Set JWT user id claim")
	fs.StringVar(&c.JWT.UsernamePrefix, "jwt-username-prefix", c.JWT.UsernamePrefix, "Set prefix prepended to JWT user IDs (matching kcp --oidc-username-prefix)")
	fs.StringVar(&c.IDM.Provider, "idm-provider", c.IDM.Provider, "Set the identity provider integration: keycloak, none, or scim")
	fs.StringSliceVar(&c.IDM.ExcludedTenants, "excluded-tenants", c.IDM.ExcludedTenants, "Set IDM excluded tenants")

	fs.StringVar(&c.Keycloak.BaseURL, "keycloak-base-url", c.Keycloak.BaseURL, "Set Keycloak base URL")
	fs.StringVar(&c.Keycloak.ClientID, "keycloak-client-id", c.Keycloak.ClientID, "Set Keycloak client ID")
	fs.IntVar(&c.Keycloak.PageSize, "keycloak-page-size", c.Keycloak.PageSize, "Set Keycloak page size")
	fs.BoolVar(&c.Keycloak.Cache.Enabled, "keycloak-cache-enabled", c.Keycloak.Cache.Enabled, "Enable keycloak user cache")
	fs.DurationVar(&c.Keycloak.Cache.TTL, "keycloak-user-cache-ttl", c.Keycloak.Cache.TTL, "Set keycloak user cache TTL")

	fs.StringVar(&c.SCIM.BaseURL, "scim-base-url", c.SCIM.BaseURL, "Set SCIM 2.0 directory base URL")
	fs.StringVar(&c.SCIM.BearerToken, "scim-bearer-token", c.SCIM.BearerToken, "Set SCIM bearer token (or set SCIM_BEARER_TOKEN env var)")
	fs.StringVar(&c.SCIM.BearerTokenFile, "scim-bearer-token-file", c.SCIM.BearerTokenFile, "Set file path containing SCIM bearer token")
	fs.StringVar(&c.SCIM.CAFile, "scim-ca-file", c.SCIM.CAFile, "Set optional CA certificate bundle path for SCIM server TLS")
	fs.StringVar(&c.SCIM.EmailFilterTemplate, "scim-email-filter-template", c.SCIM.EmailFilterTemplate, "Set SCIM filter template for email lookup")
	fs.IntVar(&c.SCIM.PageSize, "scim-page-size", c.SCIM.PageSize, "Set SCIM page size")
	fs.DurationVar(&c.SCIM.Timeout, "scim-timeout", c.SCIM.Timeout, "Set SCIM HTTP request timeout")
	fs.BoolVar(&c.SCIM.Cache.Enabled, "scim-cache-enabled", c.SCIM.Cache.Enabled, "Enable SCIM user cache")
	fs.DurationVar(&c.SCIM.Cache.TTL, "scim-user-cache-ttl", c.SCIM.Cache.TTL, "Set SCIM user cache TTL")

	fs.IntVar(&c.Pagination.DefaultLimit, "pagination-default-limit", c.Pagination.DefaultLimit, "Set default pagination limit")
	fs.IntVar(&c.Pagination.DefaultPage, "pagination-default-page", c.Pagination.DefaultPage, "Set default pagination page")
	fs.StringVar(&c.Sorting.DefaultField, "sorting-default-field", c.Sorting.DefaultField, "Set default sorting field")
	fs.StringVar(&c.Sorting.DefaultDirection, "sorting-default-direction", c.Sorting.DefaultDirection, "Set default sorting direction")
	fs.StringVar(&c.Roles.FilePath, "roles-file-path", c.Roles.FilePath, "Set roles file path, empty uses the built-in default roles")
	fs.BoolVar(&c.Roles.UseProviderPermissionsRetriever, "use-provider-permissions-retriever", c.Roles.UseProviderPermissionsRetriever, "Use ProviderPermissions resources for role retrieval instead of file-based roles")
}
