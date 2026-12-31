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

package authz

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

func catalogScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, kcpapisv1alpha1.AddToScheme(s))
	require.NoError(t, kcpapisv1alpha2.AddToScheme(s))
	require.NoError(t, pmprovidersv1alpha1.AddToScheme(s))
	return s
}

// reach serves the named workspaces, as an export's virtual workspace serves
// the workspaces that bind it. Any other workspace is not reached.
func reach(workspaces map[string]ctrlruntimeclient.Client) ClientFor {
	return func(name string) (ctrlruntimeclient.Client, error) {
		if c, ok := workspaces[name]; ok {
			return c, nil
		}
		return nil, fmt.Errorf("cluster %s: %w", name, multicluster.ErrClusterNotFound)
	}
}

func binding(name, export, exportCluster string, bound ...kcpapisv1alpha2.BoundAPIResource) *kcpapisv1alpha2.APIBinding {
	return &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       kcpapisv1alpha2.APIBindingSpec{Reference: kcpapisv1alpha2.BindingReference{Export: &kcpapisv1alpha2.ExportBindingReference{Name: export}}},
		Status:     kcpapisv1alpha2.APIBindingStatus{APIExportClusterName: exportCluster, BoundResources: bound},
	}
}

func bound(group, resource string) kcpapisv1alpha2.BoundAPIResource {
	return kcpapisv1alpha2.BoundAPIResource{Group: group, Resource: resource, Schema: kcpapisv1alpha2.BoundAPIResourceSchema{Name: "v1." + resource + "." + group}}
}

func resourceSchema(group, plural, singular string) *kcpapisv1alpha1.APIResourceSchema {
	return &kcpapisv1alpha1.APIResourceSchema{
		ObjectMeta: metav1.ObjectMeta{Name: "v1." + plural + "." + group},
		Spec:       kcpapisv1alpha1.APIResourceSchemaSpec{Group: group, Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: plural, Singular: singular}, Scope: apiextensionsv1.ClusterScoped},
	}
}

func permissions(name, export string, perms map[string]pmprovidersv1alpha1.ResourcePermissions) *pmprovidersv1alpha1.ProviderPermissions {
	return &pmprovidersv1alpha1.ProviderPermissions{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: pmprovidersv1alpha1.ProviderPermissionsSpec{
			APIExport:   pmprovidersv1alpha1.APIExport{Ref: pmprovidersv1alpha1.APIExportReference{Name: export}},
			Permissions: perms,
		},
	}
}

// The catalog is derived from what the OpenFGA model is generated from; no
// provider resource is named in code.
func TestBuildCatalogFollowsBindingsAndProviderPermissions(t *testing.T) {
	ctx := t.Context()
	s := catalogScheme(t)
	workspace := fake.NewClientBuilder().WithScheme(s).WithObjects(
		binding("core.platform-mesh.io", "core.platform-mesh.io", "system-cluster", bound("core.platform-mesh.io", "accounts")),
		binding("tenancy.kcp.io", "tenancy.kcp.io", "root-cluster", bound("tenancy.kcp.io", "workspaces")),
		binding("httpbin", "orchestrate.platform-mesh.io", "provider-cluster", bound("orchestrate.platform-mesh.io", "httpbins")),
		binding("assignments", "authorization.platform-mesh.io", "system-cluster"),
		binding("unbound", "pending.example.io", "elsewhere"),
	).Build()
	provider := fake.NewClientBuilder().WithScheme(s).WithObjects(
		resourceSchema("orchestrate.platform-mesh.io", "httpbins", "httpbin"),
		permissions("httpbin", "orchestrate.platform-mesh.io", map[string]pmprovidersv1alpha1.ResourcePermissions{
			"httpbin.orchestrate.platform-mesh.io": {DefaultPermissions: pmprovidersv1alpha1.DefaultPermissions{
				Delete: "owner", Get: "member", Patch: "editor or owner",
			}, AdditionalPermissions: map[string]string{"inspect": "member"}},
		}),
	).Build()
	// Internal exports and an unbound export need no provider client.
	exports := map[string]ctrlruntimeclient.Client{"provider-cluster": provider}
	core := map[string]ctrlruntimeclient.Client{"account": workspace, "provider-cluster": provider}
	catalog, err := buildCatalog(ctx, Workspaces{Core: reach(core), Providers: reach(exports)}, "account")
	require.NoError(t, err)
	member, owner := catalog.Rules["member"], catalog.Rules["owner"]
	for _, test := range []struct {
		group, resource, verb string
		member, owner         bool
	}{
		// Core module.
		{"core.platform-mesh.io", "accountinfos", "get", true, true},
		{"core.platform-mesh.io", "accounts", "create", true, true},
		{"core.platform-mesh.io", "accounts", "delete", false, true},
		{"core.platform-mesh.io", "accounts", "get_iam_users", true, true},
		{"core.platform-mesh.io", "accounts", "manage_iam_roles", false, true},
		// Generated defaults: create needs owner, the rest member.
		{"orchestrate.platform-mesh.io", "httpbins", "create", false, true},
		{"orchestrate.platform-mesh.io", "httpbins", "update", true, true},
		{"orchestrate.platform-mesh.io", "httpbins", "list", true, true},
		// ProviderPermissions overrides.
		{"orchestrate.platform-mesh.io", "httpbins", "inspect", true, true},
		{"orchestrate.platform-mesh.io", "httpbins", "delete", false, true},
		{"orchestrate.platform-mesh.io", "httpbins", "get", true, true},
		{"orchestrate.platform-mesh.io", "httpbins", "patch", false, false},
		// Generated for the resources every workspace serves.
		{"", "namespaces", "list", true, true},
		{"", "namespaces", "delete", true, true},
		{"", "namespaces", "create", false, true},
		{"", "secrets", "get", true, true},
		{"", "secrets", "create", false, true},
		{"", "configmaps", "update", true, true},
		{"apis.kcp.io", "apibindings", "get", true, true},
		{"apis.kcp.io", "apibindings", "create", false, true},
		{"apis.kcp.io", "apiexports", "create", false, false},
		// Neither role can write the RBAC objects the roles are made of.
		{"rbac.authorization.k8s.io", "clusterroles", "get", true, true},
		{"rbac.authorization.k8s.io", "clusterroles", "create", false, false},
		{"rbac.authorization.k8s.io", "roles", "create", false, false},
		{"rbac.authorization.k8s.io", "rolebindings", "create", false, false},
		{"tenancy.kcp.io", "workspaces", "create", false, false},
	} {
		require.Equal(t, test.member, allows(member, test.group, test.resource, test.verb), "member %s/%s %s", test.group, test.resource, test.verb)
		require.Equal(t, test.owner, allows(owner, test.group, test.resource, test.verb), "owner %s/%s %s", test.group, test.resource, test.verb)
	}
	require.Equal(t, []string{`patch httpbin.orchestrate.platform-mesh.io: "editor or owner"`}, catalog.NotExpressible)
	for _, rule := range owner {
		require.NotContains(t, rule.Verbs, "*")
		require.NotContains(t, rule.Resources, "*")
		require.NotContains(t, rule.Verbs, "escalate")
	}
}

func TestBuildCatalogWithoutProviderPermissionsUsesModelDefaults(t *testing.T) {
	s := catalogScheme(t)
	workspace := fake.NewClientBuilder().WithScheme(s).WithObjects(
		binding("httpbin", "orchestrate.platform-mesh.io", "provider-cluster", bound("orchestrate.platform-mesh.io", "httpbins")),
	).Build()
	provider := fake.NewClientBuilder().WithScheme(s).WithObjects(resourceSchema("orchestrate.platform-mesh.io", "httpbins", "httpbin")).Build()
	core := reach(map[string]ctrlruntimeclient.Client{"account": workspace, "provider-cluster": provider})
	for _, test := range []struct {
		name      string
		providers ClientFor
		wantErr   bool
	}{
		{"no ProviderPermissions", reach(map[string]ctrlruntimeclient.Client{"provider-cluster": provider}), false},
		// The provider workspace does not bind the providers export.
		{"providers export not bound", reach(nil), false},
		{"providers export failing", func(string) (ctrlruntimeclient.Client, error) { return nil, errors.New("unavailable") }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog, err := buildCatalog(t.Context(), Workspaces{Core: core, Providers: test.providers}, "account")
			if test.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Empty(t, catalog.NotExpressible)
			require.True(t, allows(catalog.Rules["member"], "orchestrate.platform-mesh.io", "httpbins", "delete"))
			require.False(t, allows(catalog.Rules["member"], "orchestrate.platform-mesh.io", "httpbins", "create"))
			require.True(t, allows(catalog.Rules["owner"], "orchestrate.platform-mesh.io", "httpbins", "create"))
		})
	}
}

func TestBuildCatalogSkipsInternalGatewayAndConnectionExports(t *testing.T) {
	s := catalogScheme(t)
	workspace := fake.NewClientBuilder().WithScheme(s).WithObjects(
		binding("gateway", "gateway.platform-mesh.io", "provider-cluster", bound("gateway.platform-mesh.io", "routes")),
		binding("connections", "connections.providers.platform-mesh.io", "provider-cluster", bound("providers.platform-mesh.io", "connections")),
	).Build()
	core := reach(map[string]ctrlruntimeclient.Client{"account": workspace})
	_, err := buildCatalog(t.Context(), Workspaces{Core: core}, "account")
	require.NoError(t, err)
}

func TestBuildCatalogWaitsForProvidersDiscovery(t *testing.T) {
	s := catalogScheme(t)
	workspace := fake.NewClientBuilder().WithScheme(s).WithObjects(
		binding("httpbin", "orchestrate.platform-mesh.io", "provider-cluster", bound("orchestrate.platform-mesh.io", "httpbins")),
	).Build()
	provider := fake.NewClientBuilder().WithScheme(s).WithObjects(
		resourceSchema("orchestrate.platform-mesh.io", "httpbins", "httpbin"),
		binding("providers-alias", pmprovidersv1alpha1.GroupName, "system"),
	).Build()
	workspaces := Workspaces{
		Core:      reach(map[string]ctrlruntimeclient.Client{"account": workspace, "provider-cluster": provider}),
		Providers: reach(nil),
	}
	catalog, err := buildCatalog(t.Context(), workspaces, "account")
	require.ErrorIs(t, err, multicluster.ErrClusterNotFound)
	require.Empty(t, catalog.Rules, "discovery failure must prevent replacement of existing roles")
}

func TestRolesFor(t *testing.T) {
	for _, test := range []struct {
		expression string
		roles      []string
		ok         bool
	}{
		{"owner", []string{"owner"}, true},
		{"member", []string{"member", "owner"}, true},
		{"member or owner", nil, false},
		{"owner or owner", nil, false},
		{"editor", nil, false},
		{"owner or editor", nil, false},
		{"owner from parent", nil, false},
	} {
		roles, ok := rolesFor(test.expression)
		require.Equal(t, test.ok, ok, test.expression)
		require.Equal(t, test.roles, roles, test.expression)
	}
}

func TestSelfBoundExportUsesModelDefaults(t *testing.T) {
	s := catalogScheme(t)
	b := binding("example", "example.io", "provider", bound("example.io", "widgets"))
	b.Annotations = map[string]string{"kcp.io/cluster": "provider"}
	ws := fake.NewClientBuilder().WithScheme(s).WithObjects(b, resourceSchema("example.io", "widgets", "widget"),
		permissions("example", "example.io", map[string]pmprovidersv1alpha1.ResourcePermissions{
			"widget.example.io": {DefaultPermissions: pmprovidersv1alpha1.DefaultPermissions{Create: "member"}},
		})).Build()
	catalog, err := buildCatalog(t.Context(), allFrom(func(string) (ctrlruntimeclient.Client, error) { return ws, nil }), "provider")
	require.NoError(t, err)
	require.False(t, allows(catalog.Rules[member], "example.io", "widgets", "create"))
}
