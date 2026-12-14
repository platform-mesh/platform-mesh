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

// Package pmauthenticationoperator holds what pm-authentication-operator
// needs inside kcp.
package pmauthenticationoperator

import (
	"embed"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

//go:embed base manifests
var files embed.FS

// Name is the name of the component.
const Name = "pm-authentication-operator"

// Component is the pm-authentication-operator, which makes kcp authenticate
// users whatever identity provider an installation runs with.
//
// It brings the WorkspaceType authentication, whose initializer and
// terminator the operator serves for organizations, and the
// WorkspaceAuthenticationConfiguration that makes :root:orgs trust the
// issuer users arrive with before they are in an organization: listing and
// creating organizations. The configurations of the organizations themselves
// are the operator's.
//
// The manifests need "orgsIssuerURL", "orgsAudiences", "orgsUserClaim",
// "orgsUserPrefix", "orgsGroupsClaim", "orgsGroupsPrefix", "domainCADec" and
// "featureDisableEmailVerification".
var Component = pmbootstrap.Component{
	Name:      Name,
	Base:      pmbootstrap.MustSub(files, "base"),
	Manifests: pmbootstrap.MustSub(files, "manifests"),
	WorkspaceTypes: map[string]pmbootstrap.WorkspaceTypePatch{
		"org":  {Extend: []pmbootstrap.TypeReference{{Name: "authentication", Path: pmbootstrap.RootWorkspace}}},
		"orgs": {AuthenticationConfigurations: []string{"orgs-authentication"}},
	},
}
