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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

const oidcTestProfile = `
infra: {}
components:
  services:
    infra:
      enabled: true
      values:
        kcp:
          auth:
            serviceAccount:
              enabled: true
    portal:
      enabled: true
      values:
        auth:
          default:
            clientId: welcome
            discoveryUrl: https://keycloak.example/realms/welcome/.well-known/openid-configuration
`

func Test_oidcServiceValues(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		oidc           pmcorev1alpha1.OIDCAuthentication
		accountOIDC    map[string]any
		webhookPrefix  string
		authentication map[string]any
		discoveryURL   string
	}{
		"issuer and client only leave claims and prefixes to the chart": {
			oidc: pmcorev1alpha1.OIDCAuthentication{
				IssuerURL: "https://issuer.example/dex",
				ClientID:  "platform-mesh",
			},
			accountOIDC: map[string]any{
				"issuerUrl": "https://issuer.example/dex",
				"clients":   map[string]any{"kubectl": "platform-mesh"},
			},
			authentication: map[string]any{"requireOrgGroup": true, "orgGroupPrefix": ""},
			discoveryURL:   "https://issuer.example/dex/.well-known/openid-configuration",
		},
		"kubeconfigs get their own client and scopes, the portal's client is published too": {
			oidc: pmcorev1alpha1.OIDCAuthentication{
				IssuerURL:       "https://issuer.example/dex",
				ClientID:        "platform-mesh",
				KubectlClientID: "cli",
				KubectlScopes:   []string{"email", "groups"},
			},
			accountOIDC: map[string]any{
				"issuerUrl": "https://issuer.example/dex",
				"clients":   map[string]any{"kubectl": "cli", "portal": "platform-mesh"},
				"scopes":    []any{"email", "groups"},
			},
			authentication: map[string]any{"requireOrgGroup": true, "orgGroupPrefix": ""},
			discoveryURL:   "https://issuer.example/dex/.well-known/openid-configuration",
		},
		"kubeconfigs of a confidential client get its secret": {
			oidc: pmcorev1alpha1.OIDCAuthentication{
				IssuerURL:              "https://issuer.example/dex",
				ClientID:               "platform-mesh",
				KubectlClientSecretRef: &pmcorev1alpha1.SecretKeyReference{Name: "kubectl-oidc-client", Key: "secret"},
			},
			accountOIDC: map[string]any{
				"issuerUrl": "https://issuer.example/dex",
				"clients":   map[string]any{"kubectl": "platform-mesh"},
				"clientSecretRefs": map[string]any{
					"kubectl": map[string]any{"name": "kubectl-oidc-client", "key": "secret"},
				},
			},
			authentication: map[string]any{"requireOrgGroup": true, "orgGroupPrefix": ""},
			discoveryURL:   "https://issuer.example/dex/.well-known/openid-configuration",
		},
		"claims, prefixes and the organization group prefix are handed on": {
			oidc: pmcorev1alpha1.OIDCAuthentication{
				IssuerURL:               "https://issuer.example",
				ClientID:                "platform-mesh",
				UsernameClaim:           "sub",
				GroupsClaim:             "roles",
				UsernamePrefix:          "oidc:",
				GroupsPrefix:            "oidc-groups:",
				OrganizationGroupPrefix: "pm-",
			},
			accountOIDC: map[string]any{
				"issuerUrl": "https://issuer.example",
				"clients":   map[string]any{"kubectl": "platform-mesh"},
			},
			// The webhook sees groups as kcp maps them, the rule in kcp reads the claim.
			webhookPrefix: "oidc-groups:pm-",
			authentication: map[string]any{
				"requireOrgGroup": true,
				"orgGroupPrefix":  "pm-",
				"jwt": map[string]any{
					"userIdClaim": "sub",
					"groupClaim":  "roles",
					"userPrefix":  "oidc:",
					"groupPrefix": "oidc-groups:",
				},
			},
			discoveryURL: "https://issuer.example/.well-known/openid-configuration",
		},
		"trailing slash of the issuer is not doubled in the discovery URL": {
			oidc: pmcorev1alpha1.OIDCAuthentication{
				IssuerURL: "https://issuer.example/",
				ClientID:  "platform-mesh",
			},
			accountOIDC: map[string]any{
				"issuerUrl": "https://issuer.example/",
				"clients":   map[string]any{"kubectl": "platform-mesh"},
			},
			authentication: map[string]any{"requireOrgGroup": true, "orgGroupPrefix": ""},
			discoveryURL:   "https://issuer.example/.well-known/openid-configuration",
		},
	}

	for title, cas := range cases {
		t.Run(title, func(t *testing.T) {
			t.Parallel()

			values := oidcServiceValues(&cas.oidc)

			// No "infra": kcp does not trust the issuer globally.
			assert.Equal(t, map[string]map[string]any{
				"account-operator": {
					"values": map[string]any{
						"oidc": cas.accountOIDC,
						"webhooks": map[string]any{
							"requireOrganizationGroup": true,
							"organizationGroupPrefix":  cas.webhookPrefix,
						},
					},
				},
				"pm-authentication-operator": {
					"values": cas.authentication,
				},
				"portal": {
					"values": map[string]any{
						"auth": map[string]any{
							"default": map[string]any{
								"discoveryUrl": cas.discoveryURL,
							},
						},
					},
				},
			}, values)
		})
	}
}

// oidcTestInstance returns a subroutine and a PlatformMesh with Keycloak
// disabled and an OIDC issuer set, on top of profileYAML.
func oidcTestInstance(t *testing.T, profileYAML string) (*DeploymentSubroutine, *pmcorev1alpha1.PlatformMesh) {
	t.Helper()

	sub, inst := newSubroutineWithProfile(t, profileYAML, "test-pm", "test-ns", config.RemoteClusterConfig{})
	sub.cfgOperator.KCP = config.KCPConfig{
		Namespace:      "platform-mesh-system",
		FrontProxyName: "frontproxy",
		FrontProxyPort: "8443",
	}
	inst.Spec.FeatureToggles = []pmcorev1alpha1.FeatureToggle{
		{Name: FeatureDisableKeycloak},
	}
	inst.Spec.Authentication = &pmcorev1alpha1.Authentication{
		OIDC: &pmcorev1alpha1.OIDCAuthentication{
			IssuerURL: "https://issuer.example/dex",
			ClientID:  "platform-mesh",
		},
	}
	return sub, inst
}

// servicesOf returns the merged services of the component template vars of inst.
func servicesOf(t *testing.T, sub *DeploymentSubroutine, inst *pmcorev1alpha1.PlatformMesh) map[string]any {
	t.Helper()

	result, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})
	require.NoError(t, err)
	values, ok := result["values"].(map[string]any)
	require.True(t, ok, "values is a map")
	services, ok := values["services"].(map[string]any)
	require.True(t, ok, "services is a map")
	return services
}

func Test_buildComponentsTemplateVars_OIDCAuthentication(t *testing.T) {
	t.Parallel()

	expectedExposure := map[string]any{
		"baseDomain":       "portal.localhost",
		"protocol":         "https",
		"port":             int64(8443),
		"normalizedPort":   ":8443",
		"gatewayClassName": "traefik",
	}
	const expectedFrontProxyURL = "https://frontproxy-front-proxy.platform-mesh-system:8443"

	t.Run("merges the issuer over the profile and keeps what the profile set", func(t *testing.T) {
		t.Parallel()

		sub, inst := oidcTestInstance(t, oidcTestProfile)
		services := servicesOf(t, sub, inst)

		infra, ok := services["infra"].(map[string]any)
		require.True(t, ok, "infra is a map")
		portal, ok := services["portal"].(map[string]any)
		require.True(t, ok, "portal is a map")

		assert.Equal(t, map[string]any{
			"exposure": expectedExposure,
			"keycloak": map[string]any{
				"operator": map[string]any{"enabled": false},
			},
			"kcp": map[string]any{
				"internalFrontProxyUrl": expectedFrontProxyURL,
				"auth": map[string]any{
					"serviceAccount": map[string]any{
						"enabled": true,
					},
				},
			},
		}, infra["values"], "service account authentication of the profile stays, kcp gets no global OIDC")
		assert.Equal(t, map[string]any{
			"exposure": expectedExposure,
			"kcp": map[string]any{
				"internalFrontProxyUrl": expectedFrontProxyURL,
			},
			"auth": map[string]any{
				"default": map[string]any{
					"clientId":     "welcome",
					"discoveryUrl": "https://issuer.example/dex/.well-known/openid-configuration",
				},
			},
		}, portal["values"], "the Keycloak discovery URL of the profile is replaced")
	})

	t.Run("spec.values still reaches the global OIDC value of the chart, which the operator leaves alone", func(t *testing.T) {
		t.Parallel()

		sub, inst := oidcTestInstance(t, oidcTestProfile)
		raw, err := json.Marshal(map[string]any{
			"services": map[string]any{
				"infra": map[string]any{
					"values": map[string]any{
						"kcp": map[string]any{
							"auth": map[string]any{
								"oidc": map[string]any{
									"clientID": "from-spec-values",
								},
							},
						},
					},
				},
			},
		})
		require.NoError(t, err)
		inst.Spec.Values = apiextensionsv1.JSON{Raw: raw}

		services := servicesOf(t, sub, inst)

		infra, ok := services["infra"].(map[string]any)
		require.True(t, ok, "infra is a map")
		assert.Equal(t, map[string]any{
			"exposure": expectedExposure,
			"keycloak": map[string]any{
				"operator": map[string]any{"enabled": false},
			},
			"kcp": map[string]any{
				"internalFrontProxyUrl": expectedFrontProxyURL,
				"auth": map[string]any{
					"serviceAccount": map[string]any{
						"enabled": true,
					},
					"oidc": map[string]any{
						"clientID": "from-spec-values",
					},
				},
			},
		}, infra["values"])
	})

	t.Run("a service absent from the profile receives authentication settings", func(t *testing.T) {
		t.Parallel()

		sub, inst := oidcTestInstance(t, `
infra: {}
components:
  services:
    infra:
      enabled: true
      values: {}
`)
		inst.Spec.Services = &pmcorev1alpha1.ServicesConfiguration{
			Portal: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		}
		services := servicesOf(t, sub, inst)

		assert.Contains(t, services, "infra")
		portal, ok := services["portal"].(map[string]any)
		require.True(t, ok, "portal is a map")
		assert.Equal(t, true, portal["enabled"])
		assert.Equal(t, map[string]any{
			"default": map[string]any{
				"discoveryUrl": "https://issuer.example/dex/.well-known/openid-configuration",
			},
		}, portal["values"].(map[string]any)["auth"])
	})

	t.Run("refused while Keycloak is not disabled", func(t *testing.T) {
		t.Parallel()

		sub, inst := oidcTestInstance(t, oidcTestProfile)
		inst.Spec.FeatureToggles = nil

		_, _, err := sub.buildComponentsTemplateVars(context.Background(), inst, apiextensionsv1.JSON{})

		require.Error(t, err)
		assert.ErrorContains(t, err, "spec.authentication.oidc needs the feature toggle "+FeatureDisableKeycloak)
	})

	t.Run("without spec.authentication the profile authentication is preserved", func(t *testing.T) {
		t.Parallel()

		sub, inst := oidcTestInstance(t, oidcTestProfile)
		inst.Spec.Authentication = nil

		services := servicesOf(t, sub, inst)

		portal, ok := services["portal"].(map[string]any)
		require.True(t, ok, "portal is a map")
		assert.Equal(t, map[string]any{
			"exposure": expectedExposure,
			"kcp": map[string]any{
				"internalFrontProxyUrl": expectedFrontProxyURL,
			},
			"auth": map[string]any{
				"default": map[string]any{
					"clientId":     "welcome",
					"discoveryUrl": "https://keycloak.example/realms/welcome/.well-known/openid-configuration",
				},
			},
		}, portal["values"])
	})
}

func Test_orgsAuthenticationData(t *testing.T) {
	t.Parallel()

	withToggle := func(oidc *pmcorev1alpha1.OIDCAuthentication) *pmcorev1alpha1.PlatformMesh {
		inst := &pmcorev1alpha1.PlatformMesh{}
		inst.Spec.FeatureToggles = []pmcorev1alpha1.FeatureToggle{{Name: FeatureDisableKeycloak}}
		if oidc != nil {
			inst.Spec.Authentication = &pmcorev1alpha1.Authentication{OIDC: oidc}
		}
		return inst
	}

	t.Run("Keycloak: the welcome realm", func(t *testing.T) {
		t.Parallel()
		data := orgsAuthenticationData(&pmcorev1alpha1.PlatformMesh{}, "portal.example:8443", "sub", []string{"welcome"})
		assert.Equal(t, "https://portal.example:8443/keycloak/realms/welcome", data["orgsIssuerURL"])
		assert.Equal(t, []string{"welcome"}, data["orgsAudiences"])
		assert.Equal(t, "sub", data["orgsUserClaim"])
		assert.Equal(t, "groups", data["orgsGroupsClaim"])
	})

	t.Run("shared issuer: its clients and the claim defaults", func(t *testing.T) {
		t.Parallel()
		inst := withToggle(&pmcorev1alpha1.OIDCAuthentication{IssuerURL: "https://dex.example", ClientID: "platform-mesh", KubectlClientID: "kubectl"})
		data := orgsAuthenticationData(inst, "portal.example", "sub", nil)
		assert.Equal(t, "https://dex.example", data["orgsIssuerURL"])
		assert.Equal(t, []string{"platform-mesh", "kubectl"}, data["orgsAudiences"])
		assert.Equal(t, "email", data["orgsUserClaim"])
		assert.Equal(t, "groups", data["orgsGroupsClaim"])
		assert.Equal(t, "", data["orgsUserPrefix"])
	})

	t.Run("shared issuer: one client, claims and prefixes as set", func(t *testing.T) {
		t.Parallel()
		inst := withToggle(&pmcorev1alpha1.OIDCAuthentication{
			IssuerURL: "https://dex.example", ClientID: "platform-mesh", KubectlClientID: "platform-mesh",
			UsernameClaim: "sub", GroupsClaim: "roles", UsernamePrefix: "u:", GroupsPrefix: "g:",
		})
		data := orgsAuthenticationData(inst, "portal.example", "email", nil)
		assert.Equal(t, []string{"platform-mesh"}, data["orgsAudiences"])
		assert.Equal(t, "sub", data["orgsUserClaim"])
		assert.Equal(t, "roles", data["orgsGroupsClaim"])
		assert.Equal(t, "u:", data["orgsUserPrefix"])
		assert.Equal(t, "g:", data["orgsGroupsPrefix"])
	})

	t.Run("the component needs an issuer the installation knows", func(t *testing.T) {
		t.Parallel()
		const name = "pm-authentication-operator"
		assert.True(t, ComponentEnabled(&pmcorev1alpha1.PlatformMesh{}, name))
		assert.False(t, ComponentEnabled(withToggle(nil), name))
		assert.True(t, ComponentEnabled(withToggle(&pmcorev1alpha1.OIDCAuthentication{IssuerURL: "https://dex.example", ClientID: "c"}), name))
	})
}
