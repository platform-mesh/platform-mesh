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

// Package authconfig turns the OIDC information published for an organization
// into the kcp authentication configuration of the organization's workspaces.
package authconfig

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// OrgLabel marks the WorkspaceTypes of an organization in root:orgs.
const OrgLabel = "core.platform-mesh.io/org"

// Ready reports whether oidc holds what an authentication configuration
// needs: an issuer and at least one client.
func Ready(oidc *pmcorev1alpha1.OIDCInfo) bool {
	return oidc != nil && oidc.IssuerURL != "" && len(oidc.Clients) > 0
}

// Authenticator returns the JWT authenticator that makes kcp accept the
// tokens of an organization's issuer in the workspaces of org.
//
// The audiences are the IDs of the published clients and
// cfg.AdditionalAudiences. With cfg.RequireOrgGroup a token is only accepted
// if its groups contain OrgGroup(cfg, org): that is what separates
// organizations that share an issuer. The rule reads the claim of the token,
// before cfg.GroupPrefix is put in front of its groups.
func Authenticator(cfg config.Config, org string, oidc *pmcorev1alpha1.OIDCInfo) (kcptenancyv1alpha1.JWTAuthenticator, error) {
	if !Ready(oidc) {
		return kcptenancyv1alpha1.JWTAuthenticator{}, fmt.Errorf("OIDC information of organization %s has no issuer or no clients", org)
	}

	audiences := make([]string, 0, len(oidc.Clients)+len(cfg.AdditionalAudiences))
	for clientName, clientInfo := range oidc.Clients {
		if clientInfo.ClientID == "" {
			return kcptenancyv1alpha1.JWTAuthenticator{}, fmt.Errorf("OIDC client %s of organization %s has an empty client ID", clientName, org)
		}
		audiences = append(audiences, clientInfo.ClientID)
	}
	audiences = append(audiences, cfg.AdditionalAudiences...)
	// Map order is random; keep the object stable across reconciles.
	slices.Sort(audiences)
	audiences = slices.Compact(audiences)

	jwt := kcptenancyv1alpha1.JWTAuthenticator{
		Issuer: kcptenancyv1alpha1.Issuer{
			URL:                  oidc.IssuerURL,
			CertificateAuthority: oidc.CA,
			AudienceMatchPolicy:  kcptenancyv1alpha1.AudienceMatchPolicyMatchAny,
			Audiences:            audiences,
		},
		ClaimMappings: kcptenancyv1alpha1.ClaimMappings{
			Groups: kcptenancyv1alpha1.PrefixedClaimOrExpression{
				Claim:  cfg.GroupClaim,
				Prefix: ptr.To(cfg.GroupPrefix),
			},
		},
	}

	if !cfg.DevelopmentAllowUnverifiedEmails {
		jwt.ClaimMappings.Username = kcptenancyv1alpha1.PrefixedClaimOrExpression{
			Claim:  cfg.UserClaim,
			Prefix: ptr.To(cfg.UserPrefix),
		}
	} else {
		// Development mode - allow both verified and unverified emails.
		jwt.ClaimMappings.Username = kcptenancyv1alpha1.PrefixedClaimOrExpression{
			Expression: "claims.email",
		}
		jwt.ClaimValidationRules = append(jwt.ClaimValidationRules, kcptenancyv1alpha1.ClaimValidationRule{
			Expression: "claims.?email_verified.orValue(true) == true || claims.?email_verified.orValue(true) == false",
			Message:    "Allowing both verified and unverified emails",
		})
	}

	if cfg.RequireOrgGroup {
		group := OrgGroup(cfg, org)
		jwt.ClaimValidationRules = append(jwt.ClaimValidationRules, kcptenancyv1alpha1.ClaimValidationRule{
			Expression: OrgGroupExpression(cfg.GroupClaim, group),
			Message:    fmt.Sprintf("the token must carry the group %s in the claim %s", group, cfg.GroupClaim),
		})
	}

	return jwt, nil
}

// OrgGroup returns the group whose members belong to org.
func OrgGroup(cfg config.Config, org string) string {
	return cfg.OrgGroupPrefix + org
}

// OrgGroupExpression returns the CEL expression over the claims of a token
// that holds if claim contains group. The claim may be a list of groups or a
// single group; a token without the claim does not pass.
//
// The form follows from how kcp hands the claims to CEL
// (k8s.io/apiserver/pkg/authentication/cel):
//   - they are no ordinary map, and the operator "in" fails on them at
//     evaluation: the optional index tells whether the claim is there, for
//     any claim name;
//   - they are declared as a map of string to any, and the type checker does
//     not iterate over a value of type any: hence dyn().
func OrgGroupExpression(claim, group string) string {
	c, g := strconv.Quote(claim), strconv.Quote(group)
	return fmt.Sprintf(`claims[?%[1]s].hasValue() && (type(claims[%[1]s]) == list ? dyn(claims[%[1]s]).exists(g, g == %[2]s) : claims[%[1]s] == %[2]s)`, c, g)
}

// Ensure creates or updates the WorkspaceAuthenticationConfiguration named
// org in root:orgs, reached through orgsClient, and makes every
// WorkspaceType of the organization there reference it and nothing else.
func Ensure(ctx context.Context, orgsClient ctrlruntimeclient.Client, cfg config.Config, org string, oidc *pmcorev1alpha1.OIDCInfo) error {
	jwt, err := Authenticator(cfg, org, oidc)
	if err != nil {
		return err
	}

	authConfig := &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{ObjectMeta: metav1.ObjectMeta{Name: org}}
	if _, err := controllerutil.CreateOrUpdate(ctx, orgsClient, authConfig, func() error {
		authConfig.Spec = kcptenancyv1alpha1.WorkspaceAuthenticationConfigurationSpec{
			JWT: []kcptenancyv1alpha1.JWTAuthenticator{jwt},
		}
		return nil
	}); err != nil {
		return fmt.Errorf("creating or updating WorkspaceAuthenticationConfiguration %s: %w", org, err)
	}

	return referenceFromWorkspaceTypes(ctx, orgsClient, org)
}

func referenceFromWorkspaceTypes(ctx context.Context, cl ctrlruntimeclient.Client, org string) error {
	wsTypeList := &kcptenancyv1alpha1.WorkspaceTypeList{}
	if err := cl.List(ctx, wsTypeList, ctrlruntimeclient.MatchingLabels{OrgLabel: org}); err != nil {
		return fmt.Errorf("listing WorkspaceTypes of organization %s: %w", org, err)
	}

	desired := []kcptenancyv1alpha1.AuthenticationConfigurationReference{{Name: org}}
	for _, wsType := range wsTypeList.Items {
		if equality.Semantic.DeepEqual(wsType.Spec.AuthenticationConfigurations, desired) {
			continue
		}

		original := wsType.DeepCopy()
		wsType.Spec.AuthenticationConfigurations = desired
		if err := cl.Patch(ctx, &wsType, ctrlruntimeclient.MergeFrom(original)); err != nil {
			return fmt.Errorf("patching WorkspaceType %s: %w", wsType.Name, err)
		}
	}
	return nil
}
