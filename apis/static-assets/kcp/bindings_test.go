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

package kcp

import (
	"fmt"
	"slices"
	"testing"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

var allOn = combo{keycloak: true, openfga: true, terminal: true}

// objects returns the objects of that kind in the tree of c, with the
// workspace each one is applied to.
func objects(t *testing.T, c combo, kind string) map[string][]*unstructured.Unstructured {
	t.Helper()
	out := map[string][]*unstructured.Unstructured{}
	err := pmbootstrap.Walk(tree(t, c), ".", pmbootstrap.RootWorkspace, templateData(c), func(wsPath, _ string, obj *unstructured.Unstructured) error {
		if obj.GetKind() == kind {
			out[wsPath] = append(out[wsPath], obj)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// rules returns the APIBindingRules of the tree of c by name, decoded
// strictly. They all have to be in root:platform-mesh-system, where the
// controller reads them.
func rules(t *testing.T, c combo) map[string]pmcorev1alpha1.APIBindingRule {
	t.Helper()
	out := map[string]pmcorev1alpha1.APIBindingRule{}
	for wsPath, objs := range objects(t, c, "APIBindingRule") {
		if wsPath != pmbootstrap.SystemWorkspace {
			t.Errorf("APIBindingRule %s is in %s, rules are read from %s", objs[0].GetName(), wsPath, pmbootstrap.SystemWorkspace)
		}
		for _, obj := range objs {
			if got, want := obj.GetAPIVersion(), pmcorev1alpha1.SchemeGroupVersion.String(); got != want {
				t.Errorf("APIBindingRule %s: apiVersion %s, want %s", obj.GetName(), got, want)
			}
			rule := pmcorev1alpha1.APIBindingRule{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructuredWithValidation(obj.Object, &rule, true); err != nil {
				t.Errorf("APIBindingRule %s: %v", obj.GetName(), err)
				continue
			}
			if _, twice := out[rule.Name]; twice {
				t.Errorf("APIBindingRule %s is in the tree twice", rule.Name)
			}
			out[rule.Name] = rule
		}
	}
	return out
}

// kcp applies defaultAPIBindings only when a workspace is created;
// APIBindingRules replaced them.
func TestNoDefaultAPIBindings(t *testing.T) {
	types := objects(t, allOn, "WorkspaceType")
	if len(types) == 0 {
		t.Fatal("the tree has no WorkspaceTypes")
	}
	for wsPath, objs := range types {
		for _, obj := range objs {
			if _, found, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "defaultAPIBindings"); found {
				t.Errorf("WorkspaceType %s:%s has defaultAPIBindings, bring an APIBindingRule instead", wsPath, obj.GetName())
			}
		}
	}
}

// Workspaces of the types that extend bindings wait for the controller.
// root:orgs and root:providers are created before it runs: their types must
// not extend it, an APIBinding enrols them.
func TestBindingsWorkspaceType(t *testing.T) {
	extends := map[string]bool{}
	var initializer bool
	for wsPath, objs := range objects(t, allOn, "WorkspaceType") {
		if wsPath != pmbootstrap.RootWorkspace {
			continue
		}
		for _, obj := range objs {
			if obj.GetName() == pmcorev1alpha1.BindingsWorkspaceTypeName {
				initializer, _, _ = unstructured.NestedBool(obj.Object, "spec", "initializer")
				if spec, _, _ := unstructured.NestedMap(obj.Object, "spec"); len(spec) != 1 {
					t.Errorf("WorkspaceType bindings has more than an initializer: %v", spec)
				}
			}
			with, _, _ := unstructured.NestedSlice(obj.Object, "spec", "extend", "with")
			extends[obj.GetName()] = slices.ContainsFunc(with, func(ref any) bool {
				m, _ := ref.(map[string]any)
				return m["name"] == pmcorev1alpha1.BindingsWorkspaceTypeName && m["path"] == pmbootstrap.RootWorkspace
			})
		}
	}
	if !initializer {
		t.Error("the WorkspaceType root:bindings is missing or has no initializer")
	}
	for name, want := range map[string]bool{"org": true, "account": true, "provider": true, "orgs": false, "providers": false} {
		got, ok := extends[name]
		if !ok {
			t.Errorf("the WorkspaceType root:%s is missing", name)
		} else if got != want {
			t.Errorf("WorkspaceType %s extends root:bindings: %t, want %t", name, got, want)
		}
	}

	bindings := objects(t, allOn, "APIBinding")
	for _, ws := range []string{"root:orgs", "root:providers"} {
		enrolled := slices.ContainsFunc(bindings[ws], func(obj *unstructured.Unstructured) bool {
			name, _, _ := unstructured.NestedString(obj.Object, "spec", "reference", "export", "name")
			path, _, _ := unstructured.NestedString(obj.Object, "spec", "reference", "export", "path")
			return obj.GetName() == pmcorev1alpha1.BindingsExportName && name == pmcorev1alpha1.BindingsExportName && path == pmbootstrap.SystemWorkspace
		})
		if !enrolled {
			t.Errorf("%s has no APIBinding %s", ws, pmcorev1alpha1.BindingsExportName)
		}
	}
}

// The enrolling APIBindings accept exactly the claims of the export.
func TestBindingsExportClaimsAccepted(t *testing.T) {
	claims := func(obj *unstructured.Unstructured, accepted bool) []string {
		list, _, _ := unstructured.NestedSlice(obj.Object, "spec", "permissionClaims")
		out := make([]string, 0, len(list))
		for _, c := range list {
			m, _ := c.(map[string]any)
			if accepted {
				if all, _, _ := unstructured.NestedBool(m, "selector", "matchAll"); !all || m["state"] != "Accepted" {
					t.Errorf("%s %s: claim %v is not accepted for all objects", obj.GetKind(), obj.GetName(), m["resource"])
				}
			}
			out = append(out, fmt.Sprintf("%v/%v %v", m["group"], m["resource"], m["verbs"]))
		}
		slices.Sort(out)
		return out
	}
	var want []string
	for _, obj := range objects(t, allOn, "APIExport")[pmbootstrap.SystemWorkspace] {
		if obj.GetName() == pmcorev1alpha1.BindingsExportName {
			want = claims(obj, false)
		}
	}
	if len(want) == 0 {
		t.Fatalf("the APIExport %s is missing or claims nothing", pmcorev1alpha1.BindingsExportName)
	}
	bindings := objects(t, allOn, "APIBinding")
	for _, ws := range []string{"root:orgs", "root:providers"} {
		for _, obj := range bindings[ws] {
			if obj.GetName() != pmcorev1alpha1.BindingsExportName {
				continue
			}
			if got := claims(obj, true); !slices.Equal(got, want) {
				t.Errorf("%s: the APIBinding accepts %v, the APIExport claims %v", ws, got, want)
			}
		}
	}
}

// Every export an APIResourceSchema is served through refers to a schema of
// the tree: the schema names change with the API.
func TestRuleSchemasServed(t *testing.T) {
	schemas := map[string]bool{}
	for _, obj := range objects(t, allOn, "APIResourceSchema")[pmbootstrap.SystemWorkspace] {
		schemas[obj.GetName()] = true
	}
	for export, resource := range map[string]string{"system.platform-mesh.io": "apibindingrules"} {
		var schema string
		for _, obj := range objects(t, allOn, "APIExport")[pmbootstrap.SystemWorkspace] {
			if obj.GetName() != export {
				continue
			}
			resources, _, _ := unstructured.NestedSlice(obj.Object, "spec", "resources")
			for _, r := range resources {
				if m, _ := r.(map[string]any); m["name"] == resource && m["group"] == pmcorev1alpha1.SchemeGroupVersion.Group {
					schema, _ = m["schema"].(string)
				}
			}
		}
		if schema == "" {
			t.Errorf("the APIExport %s does not serve %s", export, resource)
		} else if !schemas[schema] {
			t.Errorf("the APIExport %s serves %s with the schema %s, which the tree does not have", export, resource, schema)
		}
	}
}

func TestAPIBindingRules(t *testing.T) {
	got := rules(t, allOn)
	for name, rule := range got {
		if len(rule.Spec.Selector) == 0 {
			t.Errorf("APIBindingRule %s selects nothing", name)
		}
		for i, term := range rule.Spec.Selector {
			if len(term.WorkspaceTypes) == 0 && len(term.Paths) == 0 && term.LabelSelector == nil {
				t.Errorf("APIBindingRule %s: selector term %d is empty and selects nothing", name, i)
			}
		}
		if len(rule.Spec.Bindings) == 0 {
			t.Errorf("APIBindingRule %s binds nothing", name)
		}
		for _, b := range rule.Spec.Bindings {
			if b.Export.Name == "" || b.Export.Path == "" {
				t.Errorf("APIBindingRule %s: a binding without export name or path", name)
			}
		}
	}
	for _, name := range []string{"kcp-tenancy", "system-orgs", "core", "ui", "providers", "keycloak", "openfga-providers", "terminal"} {
		if _, ok := got[name]; !ok {
			t.Errorf("the APIBindingRule %s is missing", name)
		}
	}

	// What the WorkspaceTypes bound by default before the rules.
	exportsOf := func(wsType string) []string {
		var out []string
		for _, rule := range got {
			if !rule.Spec.Required {
				continue
			}
			for _, term := range rule.Spec.Selector {
				if !slices.Contains(term.WorkspaceTypes, pmcorev1alpha1.WorkspaceTypeReference{Name: wsType, Path: pmbootstrap.RootWorkspace}) {
					continue
				}
				for _, b := range rule.Spec.Bindings {
					out = append(out, b.Export.Path+":"+b.Export.Name)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	const sys = pmbootstrap.SystemWorkspace + ":"
	orgAndAccount := []string{
		sys + "core.platform-mesh.io", sys + "keycloak.platform-mesh.io", sys + "terminal.platform-mesh.io", sys + "ui.platform-mesh.io",
		"root:tenancy.kcp.io", "root:topology.kcp.io",
	}
	for wsType, want := range map[string][]string{
		"org":     orgAndAccount,
		"account": orgAndAccount,
		"provider": {
			sys + "core.platform-mesh.io", sys + "provider-fga.platform-mesh.io", sys + "provider-openfga.platform-mesh.io",
			sys + "providers.platform-mesh.io", sys + "ui.platform-mesh.io",
		},
		"orgs":      {"root:tenancy.kcp.io", "root:topology.kcp.io"},
		"providers": {"root:tenancy.kcp.io", "root:topology.kcp.io"},
	} {
		if have := exportsOf(wsType); !slices.Equal(have, want) {
			t.Errorf("workspaces of type %s are required to bind\n  %v, want\n  %v", wsType, have, want)
		}
	}
}

// A component that is switched off brings no rule: a required rule for an
// APIExport nobody installs would hold every new workspace in Initializing.
func TestAPIBindingRulesOfSwitchedOffComponents(t *testing.T) {
	for _, tc := range []struct {
		combo   combo
		missing []string
	}{
		{combo{keycloak: true, openfga: true, terminal: false}, []string{"terminal"}},
		{combo{keycloak: true, openfga: false, terminal: true}, []string{"openfga-providers"}},
		{combo{keycloak: false, openfga: true, terminal: true}, []string{"keycloak"}},
		{combo{}, []string{"terminal", "openfga-providers", "keycloak"}},
	} {
		t.Run(tc.combo.String(), func(t *testing.T) {
			got := rules(t, tc.combo)
			for _, name := range tc.missing {
				if _, ok := got[name]; ok {
					t.Errorf("the APIBindingRule %s is in the tree although its component is switched off", name)
				}
			}
			if want := len(rules(t, allOn)) - len(tc.missing); len(got) != want {
				t.Errorf("the tree has %d APIBindingRules, want %d", len(got), want)
			}
		})
	}
}
