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

// Package pmkeycloakoperator holds what pm-keycloak-operator needs inside kcp.
package pmkeycloakoperator

import (
	"embed"
	"encoding/base64"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed base manifests init
var files embed.FS

// Name is the name of the component.
const Name = "pm-keycloak-operator"

// Component is the pm-keycloak-operator, the identity provider Platform Mesh
// maintains itself.
//
// Always there: the keycloak.platform-mesh.io APIExport with its schemas,
// endpoint slice and binding, and the WorkspaceType keycloak, whose
// initializer and terminator the operator serves.
//
// When switched on: organizations that wait for the operator and bind its
// export, the welcome IdentityProviderConfiguration, the
// WorkspaceAuthenticationConfiguration that makes :root:orgs trust the
// welcome realm, and the admission webhook of IdentityProviderConfigurations.
//
// The manifests need "apiExportRootTenancyKcpIoIdentityHash",
// "baseDomainPort", "registrationAllowed", "userClaim", "welcomeAudiences",
// "welcomeAdditionalRedirectUris", "welcomeAdditionalPostLogoutRedirectUris",
// "domainCADec", "featureDisableEmailVerification", and for the webhook
// "featureDisableIDPWebhook" and the base64 CA bundle
// "identityproviderconfiguration-validator.webhooks.core.platform-mesh.io.ca-bundle".
var Component = pmbootstrap.Component{
	Name:      Name,
	Base:      pmbootstrap.MustSub(files, "base"),
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	Init:      pmbootstrap.MustSub(files, "init"),
	WorkspaceTypes: map[string]pmbootstrap.WorkspaceTypePatch{
		"org": {
			Extend:             []pmbootstrap.TypeReference{{Name: "keycloak", Path: pmbootstrap.RootWorkspace}},
			DefaultAPIBindings: []pmbootstrap.ExportReference{{Export: "keycloak.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}},
		},
		"account": {
			DefaultAPIBindings: []pmbootstrap.ExportReference{{Export: "keycloak.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}},
		},
		"orgs": {AuthenticationConfigurations: []string{"orgs-authentication"}},
	},
	AccountKinds: map[string][]pmbootstrap.ExportReference{
		"org":     {{Export: "keycloak.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}},
		"account": {{Export: "keycloak.platform-mesh.io", Path: pmbootstrap.SystemWorkspace}},
	},
}

// InitOptions are what the init of the component is rendered with.
type InitOptions struct {
	// WebhookCA is the PEM CA bundle of the serving certificate of the
	// IdentityProviderConfiguration webhook.
	WebhookCA []byte
	// WebhookDisabled leaves the webhook out.
	WebhookDisabled bool
}

// Data returns the options as template data.
func (o InitOptions) Data() map[string]any {
	return map[string]any{
		"identityproviderconfiguration-validator.webhooks.core.platform-mesh.io.ca-bundle": base64.StdEncoding.EncodeToString(o.WebhookCA),
		"featureDisableIDPWebhook": o.WebhookDisabled,
	}
}
