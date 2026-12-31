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

package subroutines

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

const (
	usernameClaimConflict  = "services.infra.values.kcp.auth.oidc.usernameClaim must match services.iam-service.values.jwt.userIdClaim"
	usernamePrefixConflict = "services.infra.values.kcp.auth.oidc.usernamePrefix must match services.iam-service.values.jwt.usernamePrefix"
)

func Test_iamUsernameConflicts(t *testing.T) {
	withoutKeycloak := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{
		FeatureToggles: []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}},
	}}
	services := func(provider string, oidc map[string]any) map[string]any {
		return map[string]any{
			"iam-service": map[string]any{
				"enabled": true,
				"values":  map[string]any{"idm": map[string]any{"provider": provider}},
			},
			"infra": map[string]any{
				"values": map[string]any{"kcp": map[string]any{"auth": map[string]any{"oidc": oidc}}},
			},
		}
	}

	tests := map[string]struct {
		inst     *pmcorev1alpha1.PlatformMesh
		services map[string]any
		want     []string
	}{
		"chart defaults": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true}),
		},
		"email without prefix": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": "email", "usernamePrefix": ""}),
		},
		"email with prefix -": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": "email", "usernamePrefix": "-"}),
		},
		"sub claim": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": "sub"}),
			want:     []string{usernameClaimConflict},
		},
		// The infra chart renders an empty claim, kcp-operator then omits the flag, and kcp
		// falls back to sub with an issuer prefix.
		"empty claim": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": ""}),
			want:     []string{usernameClaimConflict},
		},
		"claim of another type": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": true}),
			want:     []string{usernameClaimConflict},
		},
		"prefix": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernamePrefix": "oidc:"}),
			want:     []string{usernamePrefixConflict},
		},
		"claim and prefix": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": "sub", "usernamePrefix": "oidc:"}),
			want:     []string{usernameClaimConflict, usernamePrefixConflict},
		},
		"null prefix": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernamePrefix": nil}),
		},
		// The infra chart renders a null claim empty, like an empty one.
		"null claim": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": true, "usernameClaim": nil}),
			want:     []string{usernameClaimConflict},
		},
		"username flags in extraArgs": {
			inst: withoutKeycloak,
			services: map[string]any{
				"iam-service": map[string]any{"enabled": true, "values": map[string]any{"idm": map[string]any{"provider": "none"}}},
				"infra": map[string]any{"values": map[string]any{"kcp": map[string]any{
					"auth":       map[string]any{"oidc": map[string]any{"enabled": true}},
					"frontProxy": map[string]any{"extraArgs": []any{"--v=2", "--oidc-username-claim=sub"}},
					"rootShard":  map[string]any{"extraArgs": []any{"--feature-gates=WorkspaceAuthentication=true", "--oidc-username-prefix", "oidc:"}},
					"shards": []any{
						map[string]any{"name": "nereus"},
						map[string]any{"name": "triton", "spec": map[string]any{"extraArgs": []any{"--authentication-config=/etc/auth.yaml"}}},
					},
				}}},
			},
			want: []string{
				"services.infra.values.kcp.frontProxy.extraArgs must not set --oidc-username-claim",
				"services.infra.values.kcp.rootShard.extraArgs must not set --oidc-username-prefix",
				"services.infra.values.kcp.shards[1].spec.extraArgs must not set --authentication-config",
			},
		},
		"other extraArgs": {
			inst: withoutKeycloak,
			services: map[string]any{
				"iam-service": map[string]any{"enabled": true, "values": map[string]any{"idm": map[string]any{"provider": "none"}}},
				"infra": map[string]any{"values": map[string]any{"kcp": map[string]any{
					"auth":      map[string]any{"oidc": map[string]any{"enabled": true}},
					"rootShard": map[string]any{"extraArgs": []any{"--feature-gates=WorkspaceAuthentication=true", "--oidc-username-claimx"}},
				}}},
			},
		},
		"oidc settings that are not a map": {
			inst: withoutKeycloak,
			services: map[string]any{
				"iam-service": map[string]any{"enabled": true, "values": map[string]any{"idm": map[string]any{"provider": "none"}}},
				"infra":       map[string]any{"values": map[string]any{"kcp": map[string]any{"auth": map[string]any{"oidc": "broken"}}}},
			},
		},
		"kcp oidc disabled": {
			inst:     withoutKeycloak,
			services: services("none", map[string]any{"enabled": false, "usernameClaim": "sub"}),
		},
		"iam-service on keycloak": {
			inst:     withoutKeycloak,
			services: services("keycloak", map[string]any{"enabled": true, "usernameClaim": "sub"}),
		},
		"keycloak not disabled": {
			inst:     &pmcorev1alpha1.PlatformMesh{},
			services: services("none", map[string]any{"enabled": true, "usernameClaim": "sub"}),
		},
		"iam-service disabled": {
			inst: withoutKeycloak,
			services: map[string]any{
				"iam-service": map[string]any{"enabled": false, "values": map[string]any{"idm": map[string]any{"provider": "none"}}},
				"infra":       map[string]any{"values": map[string]any{"kcp": map[string]any{"auth": map[string]any{"oidc": map[string]any{"enabled": true, "usernameClaim": "sub"}}}}},
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, iamUsernameConflicts(tt.inst, tt.services))
		})
	}
}

const iamWithoutKeycloakServices = `
services:
  iam-service:
    enabled: true
    values:
      idm:
        provider: none
  iam-ui:
    enabled: true
    values: {}
  infra:
    enabled: true
    values: {}
  portal:
    enabled: true
    values: {}
`

func (s *TemplateVarsTestSuite) iamWithoutKeycloak(oidc *pmcorev1alpha1.OIDCAuthentication, specValues map[string]any) (*DeploymentSubroutine, *pmcorev1alpha1.PlatformMesh) {
	sub, inst := s.newSubroutineWithServices(iamWithoutKeycloakServices, config.RemoteClusterConfig{})
	inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{
		IAMService: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		IAMUI:      &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		Infra:      &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		Portal:     &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
	}
	inst.Spec.FeatureToggles = []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}}
	inst.Spec.Authentication = &pmcorev1alpha1.Authentication{OIDC: oidc}
	if specValues != nil {
		raw, err := json.Marshal(specValues)
		s.Require().NoError(err)
		inst.Spec.Values = apiextensionsv1.JSON{Raw: raw}
	}
	return sub, inst
}

func (s *TemplateVarsTestSuite) Test_buildComponentsTemplateVars_IAMWithoutKeycloakNeedsEmailUsernames() {
	oidc := func(claim, prefix string) *pmcorev1alpha1.OIDCAuthentication {
		return &pmcorev1alpha1.OIDCAuthentication{
			IssuerURL: "https://issuer.example.com", ClientID: "platform-mesh",
			UsernameClaim: claim, UsernamePrefix: prefix,
		}
	}

	for _, tc := range []struct {
		claim, prefix string
		want          []string
	}{
		{claim: "", prefix: ""},
		{claim: "email", prefix: ""},
		{claim: "email", prefix: "-"},
		{claim: "sub", prefix: ""},
		{claim: "sub", prefix: "-"},
		{claim: "email", prefix: "oidc:"},
		{claim: "preferred_username", prefix: "oidc:"},
	} {
		s.Run(fmt.Sprintf("claim %q prefix %q", tc.claim, tc.prefix), func() {
			sub, inst := s.iamWithoutKeycloak(oidc(tc.claim, tc.prefix), nil)
			_, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)
			if len(tc.want) == 0 {
				s.NoError(err)
				return
			}
			s.Require().Error(err)
			for _, want := range tc.want {
				s.Contains(err.Error(), want)
			}
		})
	}

	// spec.values can override what spec.authentication.oidc renders.
	s.Run("spec.values overrides kcp claim without matching iam-service jwt", func() {
		sub, inst := s.iamWithoutKeycloak(oidc("email", ""), map[string]any{
			"infra": map[string]any{"values": map[string]any{"kcp": map[string]any{"auth": map[string]any{"oidc": map[string]any{"usernameClaim": "sub"}}}}},
		})
		_, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)
		s.Require().Error(err)
		s.Contains(err.Error(), usernameClaimConflict)
	})
	s.Run("spec.values aligns both kcp and iam-service", func() {
		sub, inst := s.iamWithoutKeycloak(oidc("email", ""), map[string]any{
			"infra":       map[string]any{"values": map[string]any{"kcp": map[string]any{"auth": map[string]any{"oidc": map[string]any{"usernameClaim": "sub", "usernamePrefix": "oidc:"}}}}},
			"iam-service": map[string]any{"values": map[string]any{"jwt": map[string]any{"userIdClaim": "sub", "usernamePrefix": "oidc:"}}},
		})
		_, _, err := sub.buildComponentsTemplateVars(context.Background(), inst)
		s.NoError(err)
	})
}
