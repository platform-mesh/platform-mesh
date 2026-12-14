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

package authconfig

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	authenticationcel "k8s.io/apiserver/pkg/authentication/cel"
	"k8s.io/apiserver/pkg/cel/lazy"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

var testCfg = config.Config{GroupClaim: "groups", UserClaim: "email"}

func testOIDC() *pmcorev1alpha1.OIDCInfo {
	return &pmcorev1alpha1.OIDCInfo{
		IssuerURL: "https://idp.example",
		Clients:   map[string]pmcorev1alpha1.ClientInfo{"kubectl": {ClientID: "kubectl-client"}},
	}
}

func TestReady(t *testing.T) {
	assert.False(t, Ready(nil))
	assert.False(t, Ready(&pmcorev1alpha1.OIDCInfo{IssuerURL: "https://idp.example"}))
	assert.False(t, Ready(&pmcorev1alpha1.OIDCInfo{Clients: testOIDC().Clients}))
	assert.True(t, Ready(testOIDC()))
}

func TestAuthenticator_NoGroupRuleByDefault(t *testing.T) {
	jwt, err := Authenticator(testCfg, "acme", testOIDC())
	require.NoError(t, err)
	assert.Empty(t, jwt.ClaimValidationRules)
}

func TestAuthenticator_RequiresOrgGroup(t *testing.T) {
	cfg := testCfg
	cfg.RequireOrgGroup = true
	cfg.OrgGroupPrefix = "pm:"

	jwt, err := Authenticator(cfg, "acme", testOIDC())
	require.NoError(t, err)

	require.Len(t, jwt.ClaimValidationRules, 1)
	assert.Equal(t, OrgGroupExpression("groups", "pm:acme"), jwt.ClaimValidationRules[0].Expression)
	assert.Contains(t, jwt.ClaimValidationRules[0].Message, "pm:acme")
}

func TestAuthenticator_GroupRuleIsAddedToUnverifiedEmailRule(t *testing.T) {
	cfg := testCfg
	cfg.RequireOrgGroup = true
	cfg.DevelopmentAllowUnverifiedEmails = true

	jwt, err := Authenticator(cfg, "acme", testOIDC())
	require.NoError(t, err)
	assert.Len(t, jwt.ClaimValidationRules, 2)
}

func TestAuthenticator_Prefixes(t *testing.T) {
	cfg := testCfg
	cfg.UserPrefix = "u:"
	cfg.GroupPrefix = "g:"
	cfg.RequireOrgGroup = true

	jwt, err := Authenticator(cfg, "acme", testOIDC())
	require.NoError(t, err)
	assert.Equal(t, "u:", *jwt.ClaimMappings.Username.Prefix)
	assert.Equal(t, "g:", *jwt.ClaimMappings.Groups.Prefix)
	// The rule is about the claim, not about the prefixed groups.
	assert.Equal(t, OrgGroupExpression("groups", "acme"), jwt.ClaimValidationRules[0].Expression)
}

func TestAuthenticator_Errors(t *testing.T) {
	_, err := Authenticator(testCfg, "acme", nil)
	require.Error(t, err)

	oidc := testOIDC()
	oidc.Clients["broken"] = pmcorev1alpha1.ClientInfo{}
	_, err = Authenticator(testCfg, "acme", oidc)
	require.ErrorContains(t, err, "broken")
}

// claimsValue hands claims to CEL the way the OIDC authenticator of kcp does
// (k8s.io/apiserver/plugin/pkg/authenticator/token/oidc): not as a map, but
// as a value that decodes a claim when an expression reads it.
func claimsValue(t *testing.T, claims map[string]any) *lazy.MapValue {
	t.Helper()
	value := lazy.NewMapValue(types.NewObjectType("kubernetes.claims"))
	for name, claim := range claims {
		raw, err := json.Marshal(claim)
		require.NoError(t, err)
		value.Append(name, func(*lazy.MapValue) ref.Val {
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return types.NewErr("claim %q failed to unmarshal: %v", name, err)
			}
			return types.DefaultTypeAdapter.NativeToValue(decoded)
		})
	}
	return value
}

// The expression is compiled and evaluated by the compiler kcp uses for the
// rules of a WorkspaceAuthenticationConfiguration. A CEL environment of our
// own is no substitute: kcp declares the claims as a map of string to any,
// which the type checker treats unlike dyn, and passes them as a value that
// does not support every operator of a map.
func TestOrgGroupExpression(t *testing.T) {
	compiler := authenticationcel.NewDefaultCompiler()

	eval := func(t *testing.T, claim, group string, claims map[string]any) bool {
		t.Helper()
		compiled, err := compiler.CompileClaimsExpression(&authenticationcel.ClaimValidationCondition{
			Expression: OrgGroupExpression(claim, group),
		})
		require.NoError(t, err)
		results, err := authenticationcel.NewClaimsMapper([]authenticationcel.CompilationResult{compiled}).
			EvalClaimMappings(t.Context(), claimsValue(t, claims))
		require.NoError(t, err)
		require.Len(t, results, 1)
		out, ok := results[0].EvalResult.Value().(bool)
		require.True(t, ok, "the expression must evaluate to a bool")
		return out
	}

	cases := []struct {
		name   string
		claim  string
		group  string
		claims map[string]any
		want   bool
	}{
		{"group in list", "groups", "acme", map[string]any{"groups": []any{"other", "acme"}}, true},
		{"group not in list", "groups", "acme", map[string]any{"groups": []any{"other", "acme-admins"}}, false},
		{"empty list", "groups", "acme", map[string]any{"groups": []any{}}, false},
		{"single group as string", "groups", "acme", map[string]any{"groups": "acme"}, true},
		{"other single group", "groups", "acme", map[string]any{"groups": "acmee"}, false},
		{"claim missing", "groups", "acme", map[string]any{"email": "a@b.c"}, false},
		{"claim null", "groups", "acme", map[string]any{"groups": nil}, false},
		{"group among values of other types", "groups", "acme", map[string]any{"groups": []any{1, "acme"}}, true},
		{"only values of other types", "groups", "acme", map[string]any{"groups": []any{1, true}}, false},
		{"claim of another type", "groups", "acme", map[string]any{"groups": 7}, false},
		{"prefixed group", "groups", "pm:acme", map[string]any{"groups": []any{"pm:acme"}}, true},
		{"prefix must match", "groups", "pm:acme", map[string]any{"groups": []any{"acme"}}, false},
		{"claim name that is no identifier", "https://idp.example/groups", "acme", map[string]any{"https://idp.example/groups": []any{"acme"}}, true},
		{"quotes in the group", "groups", `a"c`, map[string]any{"groups": []any{`a"c`}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, eval(t, tc.claim, tc.group, tc.claims))
		})
	}
}

func TestEnsure_ReplacesReferencesOfTheOrgsWorkspaceTypes(t *testing.T) {
	scheme := runtime.NewScheme()
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(scheme))

	own := &kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-org", Labels: map[string]string{OrgLabel: "acme"}},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			AuthenticationConfigurations: []kcptenancyv1alpha1.AuthenticationConfigurationReference{{Name: "stale"}},
		},
	}
	other := &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "other-org", Labels: map[string]string{OrgLabel: "other"}}}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(own, other).Build()

	// Twice: the second run changes nothing.
	for range 2 {
		require.NoError(t, Ensure(context.Background(), cl, testCfg, "acme", testOIDC()))
	}

	var wac kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "acme"}, &wac))
	require.Len(t, wac.Spec.JWT, 1)
	assert.Equal(t, "https://idp.example", wac.Spec.JWT[0].Issuer.URL)

	var got kcptenancyv1alpha1.WorkspaceType
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "acme-org"}, &got))
	assert.Equal(t, []kcptenancyv1alpha1.AuthenticationConfigurationReference{{Name: "acme"}}, got.Spec.AuthenticationConfigurations)
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "other-org"}, &got))
	assert.Empty(t, got.Spec.AuthenticationConfigurations)
}

func TestEnsure_FailsWithoutOIDCInfo(t *testing.T) {
	scheme := runtime.NewScheme()
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(scheme))
	cl := fake.NewClientBuilder().WithScheme(scheme).Build()

	require.Error(t, Ensure(context.Background(), cl, testCfg, "acme", nil))
}
