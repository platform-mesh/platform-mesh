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

// Package config holds the configuration of the pm-authentication-operator.
package config

import (
	"github.com/spf13/pflag"
)

// OrgsClusterPath is the workspace holding the organizations and their
// WorkspaceAuthenticationConfigurations.
const OrgsClusterPath = "root:orgs"

type KCPConfig struct {
	Kubeconfig string
}

// Config struct to hold the app config
type Config struct {
	KCP               KCPConfig
	WorkspacePath     string
	WorkspaceTypeName string

	// GroupClaim and UserClaim name the token claims kcp maps to groups and
	// the username.
	GroupClaim string
	UserClaim  string
	// GroupPrefix and UserPrefix are put in front of every group and of the
	// username.
	GroupPrefix string
	UserPrefix  string
	// DevelopmentAllowUnverifiedEmails accepts tokens whose email is not verified.
	DevelopmentAllowUnverifiedEmails bool
	// AdditionalAudiences are trusted in addition to the organization's clients.
	AdditionalAudiences []string

	// RequireOrgGroup makes the workspaces of an organization accept only
	// tokens whose groups contain OrgGroupPrefix followed by the
	// organization's name. For an issuer shared by all organizations.
	RequireOrgGroup bool
	OrgGroupPrefix  string

	// CoreAPIExportEndpointSlice names the APIExportEndpointSlice of
	// core.platform-mesh.io the controller role reads AccountInfos through.
	CoreAPIExportEndpointSlice string
}

func NewConfig() Config {
	return Config{
		KCP: KCPConfig{
			Kubeconfig: "/api-kubeconfig/kubeconfig",
		},
		WorkspacePath:     "root",
		WorkspaceTypeName: "authentication",
		GroupClaim:        "groups",
		UserClaim:         "email",

		CoreAPIExportEndpointSlice: "core.platform-mesh.io",
	}
}

func (c *Config) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&c.KCP.Kubeconfig, "kcp-kubeconfig", c.KCP.Kubeconfig, "Set the kcp kubeconfig path")
	fs.StringVar(&c.WorkspacePath, "workspace-path", c.WorkspacePath, "Set the workspace path of the workspace type")
	fs.StringVar(&c.WorkspaceTypeName, "workspace-type-name", c.WorkspaceTypeName, "Set the workspace type name")
	fs.StringVar(&c.GroupClaim, "group-claim", c.GroupClaim, "Set the token group claim")
	fs.StringVar(&c.UserClaim, "user-claim", c.UserClaim, "Set the token user claim")
	fs.StringVar(&c.GroupPrefix, "group-prefix", c.GroupPrefix, "Prefix kcp puts in front of every group of a token")
	fs.StringVar(&c.UserPrefix, "user-prefix", c.UserPrefix, "Prefix kcp puts in front of the username of a token")
	fs.BoolVar(&c.DevelopmentAllowUnverifiedEmails, "development-allow-unverified-emails", c.DevelopmentAllowUnverifiedEmails, "Allow unverified emails in development mode")
	fs.BoolVar(&c.RequireOrgGroup, "require-org-group", c.RequireOrgGroup, "Only accept tokens whose groups contain the organization's group (--org-group-prefix followed by the organization's name); for an issuer shared by all organizations")
	fs.StringVar(&c.OrgGroupPrefix, "org-group-prefix", c.OrgGroupPrefix, "Prefix of the group whose members belong to an organization")
	fs.StringVar(&c.CoreAPIExportEndpointSlice, "api-export-endpoint-slice-name", c.CoreAPIExportEndpointSlice, "Set the core.platform-mesh.io APIExportEndpointSlice name")
	fs.StringSliceVar(&c.AdditionalAudiences, "additional-audiences", c.AdditionalAudiences, "Additional audiences to trust in workspace JWT authentication configurations")
}

func (c Config) InitializerName() string {
	return c.WorkspacePath + ":" + c.WorkspaceTypeName
}

func (c Config) TerminatorName() string {
	return c.WorkspacePath + ":" + c.WorkspaceTypeName
}
