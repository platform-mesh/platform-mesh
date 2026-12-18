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

package bootstrap

import (
	"errors"
	"slices"
	"testing"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func rule(name string, exports ...exportRef) *unstructured.Unstructured {
	bindings := make([]any, 0, len(exports))
	for _, e := range exports {
		bindings = append(bindings, map[string]any{"export": map[string]any{"name": e.Name, "path": e.Path}})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "core.platform-mesh.io/v1alpha1",
		"kind":       "APIBindingRule",
		"metadata":   map[string]any{"name": name},
		"spec":       map[string]any{"bindings": bindings, "required": true},
	}}
}

func installed(refs ...exportRef) func(exportRef) (bool, error) {
	return func(ref exportRef) (bool, error) { return slices.Contains(refs, ref), nil }
}

func names(objs []*unstructured.Unstructured) []string {
	out := make([]string, 0, len(objs))
	for _, obj := range objs {
		out = append(out, obj.GetName())
	}
	return out
}

func TestSelectRules(t *testing.T) {
	core := exportRef{Path: "root:platform-mesh-system", Name: "core.platform-mesh.io"}
	keycloak := exportRef{Path: "root:platform-mesh-system", Name: "keycloak.platform-mesh.io"}
	fga := exportRef{Path: "root:platform-mesh-system", Name: "provider-fga.platform-mesh.io"}
	openfga := exportRef{Path: "root:platform-mesh-system", Name: "provider-openfga.platform-mesh.io"}
	tenancy := exportRef{Path: "root", Name: "tenancy.kcp.io"}

	rules := []*unstructured.Unstructured{
		rule("core", core),
		rule("keycloak", keycloak),
		rule("kcp-tenancy", tenancy),
		// One of two exports is not enough.
		rule("openfga-providers", fga, openfga),
	}
	install, skipped, err := selectRules(rules, installed(core, tenancy, openfga))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := names(install), []string{"core", "kcp-tenancy"}; !slices.Equal(got, want) {
		t.Errorf("installed rules = %v, want %v", got, want)
	}
	if len(skipped) != 2 || !slices.Equal(skipped["keycloak"], []exportRef{keycloak}) || !slices.Equal(skipped["openfga-providers"], []exportRef{fga}) {
		t.Errorf("skipped rules = %v", skipped)
	}

	// The path counts: the same name in another workspace is another export.
	install, skipped, err = selectRules([]*unstructured.Unstructured{rule("core", core)}, installed(exportRef{Path: "root", Name: core.Name}))
	if err != nil {
		t.Fatal(err)
	}
	if len(install) != 0 || len(skipped) != 1 {
		t.Errorf("installed %v, skipped %v", names(install), skipped)
	}
}

func TestSelectRulesErrors(t *testing.T) {
	if _, _, err := selectRules([]*unstructured.Unstructured{rule("empty")}, installed()); err == nil {
		t.Error("a rule without bindings was accepted")
	}
	if _, _, err := selectRules([]*unstructured.Unstructured{rule("nameless", exportRef{Path: "root"})}, installed()); err == nil {
		t.Error("a binding without an export name was accepted")
	}
	boom := errors.New("boom")
	_, _, err := selectRules([]*unstructured.Unstructured{rule("core", exportRef{Path: "root", Name: "x"})}, func(exportRef) (bool, error) { return false, boom })
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want %v", err, boom)
	}
}

// TestManifestRules reads the rules the binary ships and checks the ones of
// the components that never run in this process are skipped.
func TestManifestRules(t *testing.T) {
	rules, err := manifestRules(newManifestData())
	if err != nil {
		t.Fatal(err)
	}
	all := names(rules)
	for _, want := range []string{"core", "kcp-tenancy", "keycloak", "system-orgs", "ui"} {
		if !slices.Contains(all, want) {
			t.Errorf("the manifests have no APIBindingRule %s: %v", want, all)
		}
	}
	install, skipped, err := selectRules(rules, func(ref exportRef) (bool, error) {
		return ref.Name != "keycloak.platform-mesh.io", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := skipped["keycloak"]; !ok || len(skipped) != 1 {
		t.Errorf("skipped = %v, want only keycloak", skipped)
	}
	if got := names(install); slices.Contains(got, "keycloak") || len(got) != len(all)-1 {
		t.Errorf("installed = %v", got)
	}
}

// TestWorkspaceTypeOrder checks a WorkspaceType is created after the ones of
// workspaceTypeFiles it extends, bindings first: installWorkspaceTypes drops
// an extend of a type that does not exist yet.
func TestWorkspaceTypeOrder(t *testing.T) {
	position := map[string]int{}
	var types []*unstructured.Unstructured
	for _, file := range workspaceTypeFiles {
		objs, err := renderFile(newManifestData(), file, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, obj := range objs {
			position[obj.GetName()] = len(types)
			types = append(types, obj)
		}
	}
	if len(types) == 0 || types[0].GetName() != pmcorev1alpha1.BindingsWorkspaceTypeName {
		t.Fatalf("WorkspaceTypes are created in the order %v, want %s first", names(types), pmcorev1alpha1.BindingsWorkspaceTypeName)
	}
	if initializer, _, _ := unstructured.NestedBool(types[0].Object, "spec", "initializer"); !initializer {
		t.Errorf("WorkspaceType %s has no initializer", types[0].GetName())
	}

	extending := 0
	for i, wst := range types {
		if _, found, _ := unstructured.NestedSlice(wst.Object, "spec", "defaultAPIBindings"); found {
			t.Errorf("WorkspaceType %s has defaultAPIBindings; its bindings come from APIBindingRules", wst.GetName())
		}
		extends, _, _ := unstructured.NestedSlice(wst.Object, "spec", "extend", "with")
		for _, e := range extends {
			ref, _ := e.(map[string]any)
			name, _ := ref["name"].(string)
			if name == pmcorev1alpha1.BindingsWorkspaceTypeName {
				extending++
			}
			if at, ok := position[name]; ok && ref["path"] == "root" && at >= i {
				t.Errorf("WorkspaceType %s is created before %s, which it extends", wst.GetName(), name)
			}
		}
	}
	// org, account and provider.
	if extending != 3 {
		t.Errorf("%d WorkspaceTypes extend %s, want 3", extending, pmcorev1alpha1.BindingsWorkspaceTypeName)
	}
}

// TestEnrolment checks the manifests enrol the two workspaces whose types do
// not extend bindings, and that everything bindingsFiles names is there.
func TestEnrolment(t *testing.T) {
	for _, dir := range []string{"03-orgs", "03-providers"} {
		exports, err := workspaceBindings(newManifestData(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(exports, pmcorev1alpha1.BindingsExportName) {
			t.Errorf("%s binds %v, not %s", dir, exports, pmcorev1alpha1.BindingsExportName)
		}
	}
	kinds := map[string]int{}
	for _, file := range bindingsFiles {
		objs, err := renderFile(newManifestData(), file, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, obj := range objs {
			kinds[obj.GetKind()]++
		}
	}
	for kind, want := range map[string]int{"APIResourceSchema": 3, "APIExport": 2, "APIExportEndpointSlice": 1} {
		if kinds[kind] != want {
			t.Errorf("bindingsFiles hold %d %s, want %d", kinds[kind], kind, want)
		}
	}
}

func export(name string, resources ...string) *unstructured.Unstructured {
	rs := make([]any, 0, len(resources))
	for _, r := range resources {
		rs = append(rs, map[string]any{"group": "core.platform-mesh.io", "name": r})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIExport",
		"metadata":   map[string]any{"name": name},
		"spec":       map[string]any{"resources": rs},
	}}
}

// TestDropServed checks an export of a component loses the resources the
// platform exports serve, and those keep theirs.
func TestDropServed(t *testing.T) {
	owner := export("system.platform-mesh.io", "apibindingrules")
	core := export("core.platform-mesh.io", "accounts", "apibindingrules", "accountinfos")
	dropped := dropServed([]*unstructured.Unstructured{owner, core}, []*unstructured.Unstructured{export("system.platform-mesh.io", "apibindingrules")})
	if got := dropped["core.platform-mesh.io"]; len(dropped) != 1 || !slices.Equal(got, []string{"apibindingrules.core.platform-mesh.io"}) {
		t.Errorf("dropped = %v", dropped)
	}
	left := func(obj *unstructured.Unstructured) []string {
		rs, _, _ := unstructured.NestedSlice(obj.Object, "spec", "resources")
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			out = append(out, r.(map[string]any)["name"].(string))
		}
		return out
	}
	if got := left(core); !slices.Equal(got, []string{"accounts", "accountinfos"}) {
		t.Errorf("core serves %v", got)
	}
	if got := left(owner); !slices.Equal(got, []string{"apibindingrules"}) {
		t.Errorf("the owner serves %v", got)
	}
}
