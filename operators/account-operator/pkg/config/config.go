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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
)

type WebhooksConfig struct {
	Enabled bool
	// Host is the address the webhook server binds to. Empty means all
	// interfaces.
	Host                   string
	CertDir                string
	Port                   int
	DenyList               string
	AdditionalAccountTypes []string
}

type WorkspaceTypeSubroutineConfig struct {
	Enabled bool
}

type WorkspaceSubroutineConfig struct {
	Enabled bool
}

type WorkspaceReadySubroutineConfig struct {
	Enabled bool
}

type AccountInfoSubroutineConfig struct {
	Enabled bool
}

type SubroutinesConfig struct {
	WorkspaceType  WorkspaceTypeSubroutineConfig
	Workspace      WorkspaceSubroutineConfig
	WorkspaceReady WorkspaceReadySubroutineConfig
	AccountInfo    AccountInfoSubroutineConfig
}

type AccountInfoControllerConfig struct {
	Enabled bool
}

type ControllersConfig struct {
	AccountInfo AccountInfoControllerConfig
}

// BindingsConfig configures the controllers that manage the APIBindings of
// the workspaces of the platform from APIBindingRules.
type BindingsConfig struct {
	// Enabled runs the initializer of the bindings WorkspaceType and the
	// controller of the workspaces that bind bindings.core.platform-mesh.io.
	Enabled bool
	// SystemWorkspace is the workspace of the APIBindingRules and of the
	// bindings.core.platform-mesh.io APIExport.
	SystemWorkspace string
	// TypeWorkspace is the workspace of the bindings WorkspaceType.
	TypeWorkspace string
	// NormalizeNames renames managed APIBindings to the name of their
	// APIExport; kcp hands their objects over to the renamed binding.
	NormalizeNames bool
	// Resync is how often a workspace is synced when nothing in it changes,
	// which is how a changed rule reaches it.
	Resync time.Duration
}

type KcpConfig struct {
	// Workspace is the workspace the component runs against in kcp: the rest
	// config, and with it the APIExportEndpointSlices and the local manager
	// client, is pointed at it. Empty keeps the workspace of the kubeconfig.
	Workspace                  string
	ApiExportEndpointSliceName string
	ProviderWorkspace          string
}

// OIDCConfig is an OIDC issuer that is the same for every account: an external
// issuer, used instead of Keycloak. Without an issuer the account-operator
// leaves the OIDC of an AccountInfo to the pm-keycloak-operator, which knows
// the realm and clients of each organization.
type OIDCConfig struct {
	IssuerURL string
	// Clients maps a client name, as consumers look it up, to its client ID.
	Clients map[string]string
	// ClientSecretsDir is a directory with one file per client of Clients that
	// is not public: the file is named after the client and holds its secret,
	// as a mounted Secret does. Read once, at startup. The secrets are
	// published as they are: they protect nothing.
	ClientSecretsDir string
	Scopes           []string
	// CAFile is a PEM file with the CA of the issuer, for an issuer whose
	// certificate is not publicly trusted. Read once, at startup.
	CAFile string
}

// Info returns what every AccountInfo has as OIDC, nil without an issuer.
func (c OIDCConfig) Info() (*pmcorev1alpha1.OIDCInfo, error) {
	if c.IssuerURL == "" {
		return nil, nil
	}
	var ca string
	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading --oidc-ca-file: %w", err)
		}
		if !strings.Contains(string(pem), "-----BEGIN CERTIFICATE-----") {
			return nil, fmt.Errorf("--oidc-ca-file %s holds no PEM certificate", c.CAFile)
		}
		ca = string(pem)
	}
	clients := make(map[string]pmcorev1alpha1.ClientInfo, len(c.Clients))
	for name, id := range c.Clients {
		secret, err := c.clientSecret(name)
		if err != nil {
			return nil, err
		}
		clients[name] = pmcorev1alpha1.ClientInfo{ClientID: id, ClientSecret: secret}
	}
	return &pmcorev1alpha1.OIDCInfo{
		IssuerURL: c.IssuerURL,
		Clients:   clients,
		Scopes:    append([]string(nil), c.Scopes...),
		CA:        ca,
	}, nil
}

// clientSecret returns the secret of the client called name, empty for a
// public client: one without a file in ClientSecretsDir.
func (c OIDCConfig) clientSecret(name string) (string, error) {
	if c.ClientSecretsDir == "" {
		return "", nil
	}
	// Client names come from the command line, not from users; still, a name
	// must not leave the directory.
	if name != filepath.Base(name) {
		return "", fmt.Errorf("client name %q cannot be a file of --oidc-client-secrets-dir", name)
	}
	raw, err := os.ReadFile(filepath.Join(c.ClientSecretsDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the secret of client %q from --oidc-client-secrets-dir: %w", name, err)
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		return "", fmt.Errorf("the secret of client %q in --oidc-client-secrets-dir is empty: leave a public client out", name)
	}
	return secret, nil
}

func (c OIDCConfig) validate() error {
	if c.IssuerURL == "" {
		if len(c.Clients) > 0 || c.ClientSecretsDir != "" || len(c.Scopes) > 0 || c.CAFile != "" {
			return errors.New("--oidc-clients, --oidc-client-secrets-dir, --oidc-scopes and --oidc-ca-file need --oidc-issuer-url")
		}
		return nil
	}
	if !strings.HasPrefix(c.IssuerURL, "https://") {
		return errors.New("--oidc-issuer-url must start with https://")
	}
	if len(c.Clients) == 0 {
		return errors.New("--oidc-issuer-url needs at least one client in --oidc-clients")
	}
	for name, id := range c.Clients {
		if name == "" || id == "" {
			return errors.New("--oidc-clients needs name=clientID pairs, both non-empty")
		}
	}
	return nil
}

type OperatorConfig struct {
	Webhooks    WebhooksConfig
	Subroutines SubroutinesConfig
	Controllers ControllersConfig
	Kcp         KcpConfig
	Bindings    BindingsConfig
	OIDC        OIDCConfig
}

// Validate reports flags that contradict each other.
func (c *OperatorConfig) Validate() error {
	return c.OIDC.validate()
}

func NewOperatorConfig() OperatorConfig {
	return OperatorConfig{
		Webhooks: WebhooksConfig{
			CertDir: "certs",
			Port:    9443,
		},
		Subroutines: SubroutinesConfig{
			WorkspaceType: WorkspaceTypeSubroutineConfig{
				Enabled: true,
			},
			Workspace: WorkspaceSubroutineConfig{
				Enabled: true,
			},
			WorkspaceReady: WorkspaceReadySubroutineConfig{
				Enabled: true,
			},
			AccountInfo: AccountInfoSubroutineConfig{
				Enabled: true,
			},
		},
		Controllers: ControllersConfig{
			AccountInfo: AccountInfoControllerConfig{
				Enabled: true,
			},
		},
		Kcp: KcpConfig{
			ApiExportEndpointSliceName: "core.platform-mesh.io",
			ProviderWorkspace:          "root",
		},
		Bindings: BindingsConfig{
			Enabled:         true,
			SystemWorkspace: "root:platform-mesh-system",
			TypeWorkspace:   "root",
			NormalizeNames:  true,
			Resync:          30 * time.Second,
		},
	}
}

func (c *OperatorConfig) AddFlags(fs *pflag.FlagSet) {
	fs.BoolVar(&c.Webhooks.Enabled, "webhooks-enabled", c.Webhooks.Enabled, "Enable webhook server")
	fs.StringVar(&c.Webhooks.Host, "webhooks-host", c.Webhooks.Host, "Set the address the webhook server binds to; empty means all interfaces")
	fs.StringVar(&c.Webhooks.CertDir, "webhooks-cert-dir", c.Webhooks.CertDir, "Set webhook certificate directory")
	fs.IntVar(&c.Webhooks.Port, "webhooks-port", c.Webhooks.Port, "Set webhook server port")
	fs.StringVar(&c.Webhooks.DenyList, "webhooks-deny-list", c.Webhooks.DenyList, "Comma-separated list of denied account names")
	fs.StringSliceVar(&c.Webhooks.AdditionalAccountTypes, "webhooks-additional-account-types", c.Webhooks.AdditionalAccountTypes, "Additional allowed account types")

	fs.BoolVar(&c.Subroutines.WorkspaceType.Enabled, "subroutines-workspace-type-enabled", c.Subroutines.WorkspaceType.Enabled, "Enable workspace type subroutine")
	fs.BoolVar(&c.Subroutines.Workspace.Enabled, "subroutines-workspace-enabled", c.Subroutines.Workspace.Enabled, "Enable workspace subroutine")
	fs.BoolVar(&c.Subroutines.WorkspaceReady.Enabled, "subroutines-workspace-ready-enabled", c.Subroutines.WorkspaceReady.Enabled, "Enable workspace ready subroutine")
	fs.BoolVar(&c.Subroutines.AccountInfo.Enabled, "subroutines-account-info-enabled", c.Subroutines.AccountInfo.Enabled, "Enable account info subroutine")

	fs.BoolVar(&c.Controllers.AccountInfo.Enabled, "controllers-account-info-enabled", c.Controllers.AccountInfo.Enabled, "Enable account info controller")

	fs.StringVar(&c.Kcp.Workspace, "kcp-workspace", c.Kcp.Workspace, "Workspace the component runs against in kcp, replacing the path of the kubeconfig; empty keeps the workspace the kubeconfig points at")
	fs.StringVar(&c.Kcp.ApiExportEndpointSliceName, "kcp-api-export-endpoint-slice-name", c.Kcp.ApiExportEndpointSliceName, "Set APIExportEndpointSlice name")
	fs.StringVar(&c.Kcp.ProviderWorkspace, "kcp-provider-workspace", c.Kcp.ProviderWorkspace, "Set provider workspace")

	fs.BoolVar(&c.Bindings.Enabled, "bindings-enabled", c.Bindings.Enabled, "Manage the APIBindings of workspaces from APIBindingRules: serve the initializer of the bindings WorkspaceType and keep the workspaces that bind bindings.core.platform-mesh.io at what the rules ask for")
	fs.StringVar(&c.Bindings.SystemWorkspace, "bindings-system-workspace", c.Bindings.SystemWorkspace, "Workspace of the APIBindingRules and of the bindings.core.platform-mesh.io APIExport")
	fs.StringVar(&c.Bindings.TypeWorkspace, "bindings-type-workspace", c.Bindings.TypeWorkspace, "Workspace of the bindings WorkspaceType")
	fs.BoolVar(&c.Bindings.NormalizeNames, "bindings-normalize-names", c.Bindings.NormalizeNames, "Rename managed APIBindings to the name of their APIExport, as in core.platform-mesh.io instead of core.platform-mesh.io-apyj6; kcp hands the objects over before the old binding goes")
	fs.DurationVar(&c.Bindings.Resync, "bindings-resync", c.Bindings.Resync, "How often a workspace is synced when nothing in it changes, which is how a changed APIBindingRule reaches it")

	fs.StringVar(&c.OIDC.IssuerURL, "oidc-issuer-url", c.OIDC.IssuerURL, "External OIDC issuer to publish in every AccountInfo; leave empty with Keycloak, whose operator publishes the realm of each organization")
	fs.StringToStringVar(&c.OIDC.Clients, "oidc-clients", c.OIDC.Clients, "Clients of --oidc-issuer-url as name=clientID pairs, e.g. kubectl=platform-mesh")
	fs.StringVar(&c.OIDC.ClientSecretsDir, "oidc-client-secrets-dir", c.OIDC.ClientSecretsDir, "Directory with the secrets of the clients of --oidc-clients that are not public, one file per client named after it, as a mounted Secret; published in every AccountInfo, so they protect nothing")
	fs.StringSliceVar(&c.OIDC.Scopes, "oidc-scopes", c.OIDC.Scopes, "Scopes clients of --oidc-issuer-url request besides openid, e.g. email,groups")
	fs.StringVar(&c.OIDC.CAFile, "oidc-ca-file", c.OIDC.CAFile, "PEM file with the CA of --oidc-issuer-url, published for clients to verify the issuer with; leave empty for a publicly trusted certificate")
}
