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
	"github.com/stretchr/testify/require"
)

func TestNewServiceConfigDefaults(t *testing.T) {
	t.Parallel()

	cfg := NewServiceConfig()

	require.Equal(t, 8080, cfg.Port)
	require.Equal(t, "openfga:8081", cfg.OpenFGA.GRPCAddr)
	require.Equal(t, 5*time.Minute, cfg.OpenFGA.StoreCacheTTL)
	require.Equal(t, "sub", cfg.JWT.UserIDClaim)
	require.Equal(t, "", cfg.JWT.UsernamePrefix)
	require.Equal(t, []string{"welcome"}, cfg.IDM.ExcludedTenants)
	require.Equal(t, "https://portal.dev.local:8443/keycloak", cfg.Keycloak.BaseURL)
	require.Equal(t, "iam", cfg.Keycloak.ClientID)
	require.Equal(t, "", cfg.Keycloak.ClientSecret)
	require.Equal(t, 100, cfg.Keycloak.PageSize)
	require.True(t, cfg.Keycloak.Cache.Enabled)
	require.Equal(t, time.Hour, cfg.Keycloak.Cache.TTL)
	require.Equal(t, "", cfg.SCIM.BaseURL)
	require.Equal(t, "", cfg.SCIM.BearerToken)
	require.Equal(t, `emails.value eq "%s"`, cfg.SCIM.EmailFilterTemplate)
	require.Equal(t, 100, cfg.SCIM.PageSize)
	require.Equal(t, 10*time.Second, cfg.SCIM.Timeout)
	require.True(t, cfg.SCIM.Cache.Enabled)
	require.Equal(t, time.Hour, cfg.SCIM.Cache.TTL)
	require.Equal(t, 10, cfg.Pagination.DefaultLimit)
	require.Equal(t, 1, cfg.Pagination.DefaultPage)
	require.Equal(t, "LastName", cfg.Sorting.DefaultField)
	require.Equal(t, "ASC", cfg.Sorting.DefaultDirection)
	require.Equal(t, "input/roles.yaml", cfg.Roles.FilePath)
}

func TestAddFlagsParsesIntoServiceConfig(t *testing.T) {
	t.Parallel()

	cfg := NewServiceConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	err := fs.Parse([]string{
		"--port=9090",
		"--openfga-grpc-addr=fga.example:9443",
		"--openfga-store-cache-ttl=30s",
		"--jwt-user-id-claim=user_id",
		"--jwt-username-prefix=oidc:",
		"--idm-provider=scim",
		"--excluded-tenants=welcome,tenant-a",
		"--keycloak-base-url=https://keycloak.example.local",
		"--keycloak-client-id=test-client",
		"--keycloak-page-size=200",
		"--keycloak-cache-enabled=false",
		"--keycloak-user-cache-ttl=90m",
		"--scim-base-url=https://scim.example.local/v2",
		"--scim-bearer-token=secret-token",
		"--scim-bearer-token-file=/etc/scim/token",
		"--scim-ca-file=/etc/scim/ca.crt",
		"--scim-email-filter-template=userName eq \"%s\"",
		"--scim-page-size=50",
		"--scim-timeout=15s",
		"--scim-cache-enabled=false",
		"--scim-user-cache-ttl=30m",
		"--pagination-default-limit=50",
		"--pagination-default-page=3",
		"--sorting-default-field=FirstName",
		"--sorting-default-direction=DESC",
		"--roles-file-path=/tmp/roles.yaml",
	})
	require.NoError(t, err)

	require.Equal(t, 9090, cfg.Port)
	require.Equal(t, "fga.example:9443", cfg.OpenFGA.GRPCAddr)
	require.Equal(t, 30*time.Second, cfg.OpenFGA.StoreCacheTTL)
	require.Equal(t, "user_id", cfg.JWT.UserIDClaim)
	require.Equal(t, "oidc:", cfg.JWT.UsernamePrefix)
	require.Equal(t, "scim", cfg.IDM.Provider)
	require.Equal(t, []string{"welcome", "tenant-a"}, cfg.IDM.ExcludedTenants)
	require.Equal(t, "https://keycloak.example.local", cfg.Keycloak.BaseURL)
	require.Equal(t, "test-client", cfg.Keycloak.ClientID)
	require.Equal(t, "", cfg.Keycloak.ClientSecret)
	require.Equal(t, 200, cfg.Keycloak.PageSize)
	require.False(t, cfg.Keycloak.Cache.Enabled)
	require.Equal(t, 90*time.Minute, cfg.Keycloak.Cache.TTL)
	require.Equal(t, "https://scim.example.local/v2", cfg.SCIM.BaseURL)
	require.Equal(t, "secret-token", cfg.SCIM.BearerToken)
	require.Equal(t, "/etc/scim/token", cfg.SCIM.BearerTokenFile)
	require.Equal(t, "/etc/scim/ca.crt", cfg.SCIM.CAFile)
	require.Equal(t, `userName eq "%s"`, cfg.SCIM.EmailFilterTemplate)
	require.Equal(t, 50, cfg.SCIM.PageSize)
	require.Equal(t, 15*time.Second, cfg.SCIM.Timeout)
	require.False(t, cfg.SCIM.Cache.Enabled)
	require.Equal(t, 30*time.Minute, cfg.SCIM.Cache.TTL)
	require.Equal(t, 50, cfg.Pagination.DefaultLimit)
	require.Equal(t, 3, cfg.Pagination.DefaultPage)
	require.Equal(t, "FirstName", cfg.Sorting.DefaultField)
	require.Equal(t, "DESC", cfg.Sorting.DefaultDirection)
	require.Equal(t, "/tmp/roles.yaml", cfg.Roles.FilePath)
}

func TestNewServiceConfigReadsSecretsFromEnv(t *testing.T) {
	t.Setenv("KEYCLOAK_CLIENT_SECRET", "test-secret")
	t.Setenv("SCIM_BEARER_TOKEN", "scim-secret")

	cfg := NewServiceConfig()

	require.Equal(t, "test-secret", cfg.Keycloak.ClientSecret)
	require.Equal(t, "scim-secret", cfg.SCIM.BearerToken)
}
