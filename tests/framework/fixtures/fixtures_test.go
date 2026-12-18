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

package fixtures

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/bindings"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

const manifests = `
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: core.platform-mesh.io
spec:
  permissionClaims:
  - group: tenancy.kcp.io
    resource: workspaces
    identityHash: '{{ .data.apiExportRootTenancyKcpIoIdentityHash }}'
    verbs: null
  - group: core.kcp.io
    resource: logicalclusters
    identityHash: ""
    verbs: ["get"]
---
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
---
apiVersion: apis.kcp.io/v1alpha1
kind: APIResourceSchema
metadata:
  name: v1.accounts.core.platform-mesh.io
`

func TestDecodeSortPatch(t *testing.T) {
	objs := Decode(t, []byte(manifests))
	require.Len(t, objs, 3, "empty documents are skipped")

	sorted := sortForApply(objs)
	kinds := make([]string, 0, len(sorted))
	for _, obj := range sorted {
		kinds = append(kinds, obj.GetKind())
	}
	require.Equal(t, []string{"APIResourceSchema", "APIExport", "ConfigMap"}, kinds)

	ids := identities{}
	ids.add("tenancy.kcp.io", "workspaces", "tenancy-hash")
	ids.add("core.kcp.io", "shards", "shards-hash")
	export := objs[0]
	ids.patch(export)

	claims, _, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	require.NoError(t, err)
	require.Equal(t, "tenancy-hash", claims[0].(map[string]any)["identityHash"])
	require.Equal(t, []any{"*"}, claims[0].(map[string]any)["verbs"])
	require.Empty(t, claims[1].(map[string]any)["identityHash"], "a claim on a built-in resource keeps its empty hash")
	require.Equal(t, []any{"get"}, claims[1].(map[string]any)["verbs"])
}

// The WorkspaceTypes say nothing about APIBindings any more: org, account
// and provider extend root:bindings, whose initializer holds their
// workspaces until the APIBindingRules are met; orgs and providers do not.
func TestWorkspaceTypesDecode(t *testing.T) {
	extendsBindings := map[string]bool{}
	for _, file := range workspaceTypeFiles {
		objs := readRendered(t, kcpTree, file)
		require.Len(t, objs, 1, file)
		wst := objs[0]
		require.Equal(t, "WorkspaceType", wst.GetKind(), file)
		_, found, err := unstructured.NestedFieldNoCopy(wst.Object, "spec", "defaultAPIBindings")
		require.NoError(t, err, file)
		require.False(t, found, "%s: spec.defaultAPIBindings is gone, APIBindingRules say what a workspace binds", file)

		extends, _, _ := unstructured.NestedSlice(wst.Object, "spec", "extend", "with")
		for _, e := range extends {
			ref := e.(map[string]any)
			if ref["name"] == pmcorev1alpha1.BindingsWorkspaceTypeName && ref["path"] == "root" {
				extendsBindings[wst.GetName()] = true
			}
		}
		if wst.GetName() == pmcorev1alpha1.BindingsWorkspaceTypeName {
			initializer, _, _ := unstructured.NestedBool(wst.Object, "spec", "initializer")
			require.True(t, initializer, "the bindings type has the initializer the controller serves")
			require.Empty(t, extends)
		}
	}
	require.Equal(t, pmcorev1alpha1.BindingsWorkspaceTypeName, readRendered(t, kcpTree, workspaceTypeFiles[0])[0].GetName(),
		"the bindings type is created before the types extending it")
	require.Equal(t, map[string]bool{"org": true, "account": true, "provider": true}, extendsBindings)
}

// :root:orgs is of a type that does not extend root:bindings, so the
// manifests enrol it with a binding, next to the exports of the components.
func TestOrgsBindings(t *testing.T) {
	require.Equal(t, []string{pmcorev1alpha1.BindingsExportName, "core.platform-mesh.io"}, orgsBindings(t))
}

func decodeRule(t *testing.T, obj *unstructured.Unstructured) *pmcorev1alpha1.APIBindingRule {
	t.Helper()
	rule := &pmcorev1alpha1.APIBindingRule{}
	require.NoError(t, runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, rule))
	return rule
}

// The fixtures install the rules of the manifests for the exports a suite
// installed, and only those: a required rule whose export is missing keeps
// every new workspace it selects in Initializing.
func TestInstalledBindings(t *testing.T) {
	system := "root:platform-mesh-system"
	installed := map[pmcorev1alpha1.ExportReference]bool{
		{Path: "root", Name: "tenancy.kcp.io"}:        true,
		{Path: "root", Name: "topology.kcp.io"}:       true,
		{Path: system, Name: "core.platform-mesh.io"}: true,
		{Path: system, Name: SystemExport}:            true,
	}
	exists := func(ref pmcorev1alpha1.ExportReference) bool { return installed[ref] }

	kept := map[string]*pmcorev1alpha1.APIBindingRule{}
	var left []string
	for _, obj := range readRendered(t, kcpTree, bindingRuleGlob) {
		require.Equal(t, "APIBindingRule", obj.GetKind())
		require.NoError(t, bindings.Validate(decodeRule(t, obj)), "rule %s of the manifests", obj.GetName())
		out, dropped := installedBindings(t, obj, exists)
		if out == nil {
			require.NotEmpty(t, dropped)
			left = append(left, obj.GetName())
			continue
		}
		kept[obj.GetName()] = decodeRule(t, out)
	}
	require.ElementsMatch(t, []string{"core", "kcp-tenancy", "system-orgs"}, slices.Collect(maps.Keys(kept)))
	require.ElementsMatch(t, []string{"providers", "ui"}, left, "rules of exports that are not installed; the optional components are off")
	for name, rule := range kept {
		require.NoError(t, bindings.Validate(rule), name)
		for _, b := range rule.Spec.Bindings {
			require.True(t, installed[b.Export], "rule %s binds %s:%s", name, b.Export.Path, b.Export.Name)
		}
	}

	// What an organization gets from them.
	org := bindings.Workspace{Path: "root:orgs:acme", Type: "root:org", Types: []string{"root:org", "root:bindings"}}
	var exports []string //nolint:prealloc // the number of wanted exports is what is under test
	for _, w := range bindings.Evaluate([]pmcorev1alpha1.APIBindingRule{*kept["core"], *kept["kcp-tenancy"], *kept["system-orgs"]}, org) {
		require.True(t, w.Required, w.Export.Name)
		exports = append(exports, w.Export.Name)
	}
	require.Equal(t, []string{"tenancy.kcp.io", "topology.kcp.io", "core.platform-mesh.io"}, exports)

	// A rule of two exports keeps the one that is installed.
	two := Decode(t, []byte(`
apiVersion: core.platform-mesh.io/v1alpha1
kind: APIBindingRule
metadata:
  name: two
spec:
  selector:
  - paths: ["root:orgs:*"]
  bindings:
  - export: {name: core.platform-mesh.io, path: root:platform-mesh-system}
  - export: {name: missing.platform-mesh.io, path: root:platform-mesh-system}
  required: true
`))[0]
	out, dropped := installedBindings(t, two, exists)
	require.Equal(t, []pmcorev1alpha1.ExportReference{{Path: system, Name: "missing.platform-mesh.io"}}, dropped)
	rule := decodeRule(t, out)
	require.Len(t, rule.Spec.Bindings, 1)
	require.Equal(t, "core.platform-mesh.io", rule.Spec.Bindings[0].Export.Name)
	require.True(t, rule.Spec.Required)
	all, _, _ := unstructured.NestedSlice(two.Object, "spec", "bindings")
	require.Len(t, all, 2, "the rule passed in is left as it is")
}

// WithBindingRule is what WithDefaultBindings was: workspaces of a type, and
// of the types extending it, bind an export before they become Ready.
func TestBindingRule(t *testing.T) {
	o := &options{}
	WithBindingRule("org", "openfga.platform-mesh.io", "other.platform-mesh.io")(o)
	require.True(t, o.workspaceTypes)
	require.Len(t, o.rules, 2)

	rule := decodeRule(t, o.rules[0])
	require.Equal(t, "fixture-org-openfga.platform-mesh.io", rule.Name)
	require.NoError(t, bindings.Validate(rule))
	require.True(t, rule.Spec.Required)
	require.Equal(t, []pmcorev1alpha1.RuleBinding{{Export: pmcorev1alpha1.ExportReference{Name: "openfga.platform-mesh.io", Path: "root:platform-mesh-system"}}}, rule.Spec.Bindings)

	require.True(t, bindings.Matches(rule, bindings.Workspace{Path: "root:orgs:acme", Types: []string{"root:acme-org", "root:org", "root:bindings"}}), "a type extending org")
	require.False(t, bindings.Matches(rule, bindings.Workspace{Path: "root:orgs:acme:team", Types: []string{"root:account", "root:universal", "root:bindings"}}))
}

// What the platform serves from its own exports is taken out of the other
// exports, or the two could not be bound in one workspace.
func TestDropPlatformResources(t *testing.T) {
	objs := Decode(t, []byte(`
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: core.platform-mesh.io
spec:
  resources:
  - {group: core.platform-mesh.io, name: accounts, schema: v1.accounts.core.platform-mesh.io, storage: {crd: {}}}
  - {group: core.platform-mesh.io, name: apiexportpolicies, schema: v1.apiexportpolicies.core.platform-mesh.io, storage: {crd: {}}}
  - {group: core.platform-mesh.io, name: apibindingrules, schema: v1.apibindingrules.core.platform-mesh.io, storage: {crd: {}}}
  - {group: other.platform-mesh.io, name: apibindingrules, schema: v1.apibindingrules.other.platform-mesh.io, storage: {crd: {}}}
---
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: system.platform-mesh.io
spec:
  resources:
  - {group: core.platform-mesh.io, name: apibindingrules, schema: v1.apibindingrules.core.platform-mesh.io, storage: {crd: {}}}
`))
	out := dropPlatformResources(t, objs)
	require.Equal(t, []string{"accounts.core.platform-mesh.io", "apibindingrules.other.platform-mesh.io"}, exportResources(out[0]))
	require.Equal(t, []string{"apibindingrules.core.platform-mesh.io"}, exportResources(out[1]), "the platform's own export keeps it")

	// The exports this is about are the ones the fixtures install.
	var platform []string
	for _, glob := range bindingsGlobs {
		for _, obj := range readRendered(t, kcpmanifests.Platform, glob) {
			if obj.GetKind() != "APIExport" {
				continue
			}
			platform = append(platform, obj.GetName())
			if obj.GetName() == pmcorev1alpha1.BindingsExportName {
				require.Empty(t, exportResources(obj), "%s enrols a workspace and serves nothing", obj.GetName())
			} else {
				require.NotEmpty(t, exportResources(obj), obj.GetName())
			}
		}
	}
	require.ElementsMatch(t, platformExports, platform)
}

func TestRenderMissingKey(t *testing.T) {
	out := Render(t, []byte("a: {{ .x }}\n{{- if eq .y \"true\" }}\nb: 1\n{{- end }}\n"), map[string]any{"x": "1", "y": "false"})
	require.Equal(t, "a: 1\n", string(out))
}

func TestBindingFor(t *testing.T) {
	export := &kcpapisv1alpha2.APIExport{
		ObjectMeta: metav1.ObjectMeta{Name: "core.platform-mesh.io"},
		Spec: kcpapisv1alpha2.APIExportSpec{
			PermissionClaims: []kcpapisv1alpha2.PermissionClaim{
				{GroupResource: kcpapisv1alpha2.GroupResource{Group: "tenancy.kcp.io", Resource: "workspaces"}, IdentityHash: "abc", Verbs: []string{"*"}},
				{
					GroupResource: kcpapisv1alpha2.GroupResource{Group: "", Resource: "secrets"},
					Verbs:         []string{"get"},
					DefaultSelector: &kcpapisv1alpha2.PermissionClaimSelector{LabelSelector: metav1.LabelSelector{
						MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "core.platform-mesh.io/idp-name", Operator: metav1.LabelSelectorOpExists}},
					}},
				},
			},
		},
	}
	binding := BindingFor(export, logicalcluster.NewPath("root:platform-mesh-system"))

	require.Equal(t, "core.platform-mesh.io", binding.Name)
	require.Equal(t, &kcpapisv1alpha2.ExportBindingReference{Path: "root:platform-mesh-system", Name: "core.platform-mesh.io"}, binding.Spec.Reference.Export)
	require.Len(t, binding.Spec.PermissionClaims, 2)

	workspaces := binding.Spec.PermissionClaims[0]
	require.Equal(t, kcpapisv1alpha2.ClaimAccepted, workspaces.State)
	require.Equal(t, "abc", workspaces.IdentityHash, "the export's identity hash is kept")
	require.Equal(t, []string{"*"}, workspaces.Verbs)
	require.True(t, workspaces.Selector.MatchAll, "a claim without defaultSelector is accepted with matchAll")

	secrets := binding.Spec.PermissionClaims[1]
	require.False(t, secrets.Selector.MatchAll)
	require.Equal(t, export.Spec.PermissionClaims[1].DefaultSelector.MatchExpressions, secrets.Selector.MatchExpressions, "a defaultSelector is accepted as is")
}

func TestSplitExport(t *testing.T) {
	objs := Decode(t, []byte(`
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: core.platform-mesh.io
spec:
  resources:
  - group: core.platform-mesh.io
    name: accounts
    schema: v1.accounts.core.platform-mesh.io
    storage: {crd: {}}
  - group: core.platform-mesh.io
    name: stores
    schema: v1.stores.core.platform-mesh.io
    storage: {crd: {}}
`))
	out := splitExport(t, objs, exportSplit{name: "fga.platform-mesh.io", from: "core.platform-mesh.io", resources: []string{"stores"}})
	require.Len(t, out, 2)

	core, fga := out[0], out[1]
	names := func(obj *unstructured.Unstructured) []string {
		resources, _, _ := unstructured.NestedSlice(obj.Object, "spec", "resources")
		names := make([]string, 0, len(resources))
		for _, r := range resources {
			names = append(names, r.(map[string]any)["name"].(string))
		}
		return names
	}
	require.Equal(t, []string{"accounts"}, names(core), "the moved resource leaves the source export")
	require.Equal(t, "fga.platform-mesh.io", fga.GetName())
	require.Equal(t, "APIExport", fga.GetKind())
	require.Equal(t, []string{"stores"}, names(fga))
	secret, _, _ := unstructured.NestedString(fga.Object, "spec", "identity", "secretRef", "name")
	require.Equal(t, "core.platform-mesh.io", secret, "the new export shares the source's identity")
}
