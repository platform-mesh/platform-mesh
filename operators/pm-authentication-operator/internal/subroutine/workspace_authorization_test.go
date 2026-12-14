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

package subroutine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/pm-authentication-operator/internal/subroutine/mocks"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	testOrg    = "acme"
	testIssuer = "https://idp.example/realms/acme"
)

var testCfg = config.Config{GroupClaim: "groups", UserClaim: "email"}

// newWorkspaceAuthSubroutine returns a subroutine whose organization
// workspace holds workspaceObjs and whose root:orgs holds orgsObjs.
func newWorkspaceAuthSubroutine(t *testing.T, cfg config.Config, workspaceObjs, orgsObjs []ctrlruntimeclient.Object) (*workspaceAuthSubroutine, ctrlruntimeclient.Client) {
	t.Helper()

	orgsClient := newOrgResourceFakeClient(t, orgsObjs...)

	cluster := mocks.NewMockCluster(t)
	cluster.EXPECT().GetClient().Return(newOrgResourceFakeClient(t, workspaceObjs...)).Maybe()
	mgr := mocks.NewMockManager(t)
	mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil).Maybe()
	clientGetter := mocks.NewMockKCPClientGetter(t)
	clientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, config.OrgsClusterPath).Return(orgsClient, nil).Maybe()

	return NewWorkspaceAuthConfigurationSubroutine(mgr, clientGetter, cfg), orgsClient
}

func accountInfo(oidc *pmcorev1alpha1.OIDCInfo) *pmcorev1alpha1.AccountInfo {
	return &pmcorev1alpha1.AccountInfo{
		ObjectMeta: metav1.ObjectMeta{Name: "account"},
		Spec:       pmcorev1alpha1.AccountInfoSpec{OIDC: oidc},
	}
}

func testOIDC() *pmcorev1alpha1.OIDCInfo {
	return &pmcorev1alpha1.OIDCInfo{
		IssuerURL: testIssuer,
		Clients: map[string]pmcorev1alpha1.ClientInfo{
			testOrg:   {ClientID: "portal-client"},
			"kubectl": {ClientID: "kubectl-client"},
		},
	}
}

func getWAC(t *testing.T, cl ctrlruntimeclient.Client) kcptenancyv1alpha1.JWTAuthenticator {
	t.Helper()

	var wac kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testOrg}, &wac))
	require.Len(t, wac.Spec.JWT, 1)
	return wac.Spec.JWT[0]
}

func TestWorkspaceAuthSubroutine_CreatesWACFromAccountInfo(t *testing.T) {
	t.Parallel()

	oidc := testOIDC()
	oidc.CA = "-----BEGIN CERTIFICATE-----"
	cfg := testCfg
	cfg.AdditionalAudiences = []string{"extra", "kubectl-client"}
	sub, orgsClient := newWorkspaceAuthSubroutine(t, cfg, []ctrlruntimeclient.Object{accountInfo(oidc)}, nil)

	result, err := sub.Initialize(context.Background(), logicalClusterForOrg(testOrg))
	require.NoError(t, err)
	assert.Equal(t, subroutines.OK(), result)

	jwt := getWAC(t, orgsClient)
	assert.Equal(t, testIssuer, jwt.Issuer.URL)
	assert.Equal(t, "-----BEGIN CERTIFICATE-----", jwt.Issuer.CertificateAuthority)
	assert.Equal(t, kcptenancyv1alpha1.AudienceMatchPolicyMatchAny, jwt.Issuer.AudienceMatchPolicy)
	assert.Equal(t, []string{"extra", "kubectl-client", "portal-client"}, jwt.Issuer.Audiences)
	assert.Equal(t, kcptenancyv1alpha1.PrefixedClaimOrExpression{Claim: "groups", Prefix: ptr.To("")}, jwt.ClaimMappings.Groups)
	assert.Equal(t, kcptenancyv1alpha1.PrefixedClaimOrExpression{Claim: "email", Prefix: ptr.To("")}, jwt.ClaimMappings.Username)
	assert.Empty(t, jwt.ClaimValidationRules)
}

func TestWorkspaceAuthSubroutine_UpdatesExistingWAC(t *testing.T) {
	t.Parallel()

	existing := orgWorkspaceAuthConfiguration(testOrg)
	existing.Spec.JWT = []kcptenancyv1alpha1.JWTAuthenticator{{Issuer: kcptenancyv1alpha1.Issuer{URL: "https://old.example/realms/acme"}}}
	sub, orgsClient := newWorkspaceAuthSubroutine(t, testCfg, []ctrlruntimeclient.Object{accountInfo(testOIDC())}, []ctrlruntimeclient.Object{existing})

	_, err := sub.Process(context.Background(), logicalClusterForOrg(testOrg))
	require.NoError(t, err)

	assert.Equal(t, testIssuer, getWAC(t, orgsClient).Issuer.URL)
}

func TestWorkspaceAuthSubroutine_UnverifiedEmails(t *testing.T) {
	t.Parallel()

	cfg := testCfg
	cfg.DevelopmentAllowUnverifiedEmails = true
	sub, orgsClient := newWorkspaceAuthSubroutine(t, cfg, []ctrlruntimeclient.Object{accountInfo(testOIDC())}, nil)

	_, err := sub.Initialize(context.Background(), logicalClusterForOrg(testOrg))
	require.NoError(t, err)

	jwt := getWAC(t, orgsClient)
	assert.Equal(t, "claims.email", jwt.ClaimMappings.Username.Expression)
	assert.Len(t, jwt.ClaimValidationRules, 1)
}

func TestWorkspaceAuthSubroutine_PatchesWorkspaceTypesOfTheOrg(t *testing.T) {
	t.Parallel()

	own := &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "acme-org", Labels: map[string]string{"core.platform-mesh.io/org": testOrg}}}
	other := &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "other-org", Labels: map[string]string{"core.platform-mesh.io/org": "other"}}}
	sub, orgsClient := newWorkspaceAuthSubroutine(t, testCfg, []ctrlruntimeclient.Object{accountInfo(testOIDC())}, []ctrlruntimeclient.Object{own, other})

	_, err := sub.Initialize(context.Background(), logicalClusterForOrg(testOrg))
	require.NoError(t, err)

	var got kcptenancyv1alpha1.WorkspaceType
	require.NoError(t, orgsClient.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "acme-org"}, &got))
	assert.Equal(t, []kcptenancyv1alpha1.AuthenticationConfigurationReference{{Name: testOrg}}, got.Spec.AuthenticationConfigurations)
	require.NoError(t, orgsClient.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "other-org"}, &got))
	assert.Empty(t, got.Spec.AuthenticationConfigurations)
}

// The identity provider's operator publishes the OIDC information on its own
// schedule: until then the subroutine waits instead of failing.
func TestWorkspaceAuthSubroutine_WaitsForOIDCInfo(t *testing.T) {
	t.Parallel()

	noIssuer := testOIDC()
	noIssuer.IssuerURL = ""
	noClients := testOIDC()
	noClients.Clients = nil

	cases := map[string][]ctrlruntimeclient.Object{
		"no AccountInfo": nil,
		"no oidc":        {accountInfo(nil)},
		"no issuer":      {accountInfo(noIssuer)},
		"no clients":     {accountInfo(noClients)},
	}
	for name, workspaceObjs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sub, orgsClient := newWorkspaceAuthSubroutine(t, testCfg, workspaceObjs, nil)

			result, err := sub.Initialize(context.Background(), logicalClusterForOrg(testOrg))
			require.NoError(t, err)
			assert.True(t, result.IsStopWithRequeue())
			assert.Equal(t, oidcInfoRequeue, result.Requeue())

			var wac kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration
			requireNotFound(t, orgsClient, &wac, testOrg)
		})
	}
}

func TestWorkspaceAuthSubroutine_Errors(t *testing.T) {
	t.Parallel()

	t.Run("no workspace path", func(t *testing.T) {
		t.Parallel()

		sub, _ := newWorkspaceAuthSubroutine(t, testCfg, nil, nil)
		_, err := sub.Initialize(context.Background(), &kcpcorev1alpha1.LogicalCluster{})
		require.Error(t, err)
	})

	t.Run("client without id", func(t *testing.T) {
		t.Parallel()

		oidc := testOIDC()
		oidc.Clients["broken"] = pmcorev1alpha1.ClientInfo{}
		sub, _ := newWorkspaceAuthSubroutine(t, testCfg, []ctrlruntimeclient.Object{accountInfo(oidc)}, nil)
		_, err := sub.Initialize(context.Background(), logicalClusterForOrg(testOrg))
		require.ErrorContains(t, err, "broken")
	})
}

func TestWorkspaceAuthConfigurationSubroutine_GetName(t *testing.T) {
	sub := NewWorkspaceAuthConfigurationSubroutine(nil, nil, config.Config{})
	assert.Equal(t, "workspaceAuthConfiguration", sub.GetName())
}
