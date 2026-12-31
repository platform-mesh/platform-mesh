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
	"fmt"
	"io/fs"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// Component is what one Platform Mesh component needs inside kcp.
//
// Installing it is split by who may do what. The component itself only ever
// writes in its own workspace (Init), as its operator identity, which is
// admin there and nowhere else. Everything that reaches further (Base,
// Manifests, WorkspaceTypes) is applied by the installer of the platform,
// the one holder of kcp admin.
type Component struct {
	// Name is the component's name, such as "account-operator".
	Name string
	// Base is the manifest tree the installer applies whether the component
	// is switched on or not: the APIs other components are built against.
	// Nil for none.
	Base fs.FS
	// Manifests is the manifest tree the installer applies when the
	// component is switched on: what it needs outside its workspace
	// (bindings in :root:orgs), and objects that are rendered with settings
	// of the installation or belong to a component that cannot talk to kcp
	// (a frontend). Nil for none.
	Manifests fs.FS
	// Init is the manifest tree the component installs itself when it is
	// switched on (see Init): its APIExports with their schemas, endpoint
	// slices and bindings, its webhooks. It holds "NN-platform-mesh-system"
	// directories only. Nil for a component that installs nothing itself.
	Init fs.FS
	// WorkspaceTypes is what the component adds to WorkspaceTypes of the
	// platform when it is switched on, by the name of the type.
	WorkspaceTypes map[string]WorkspaceTypePatch
	// AccountKinds are the exports the component adds to kinds of Accounts,
	// by the kind ("org", "account", "provider"): the account-operator binds
	// them in the workspace of every Account of the kind.
	AccountKinds map[string][]ExportReference
}

// Wiring returns c without what it installs itself. Compose it instead of c
// in an installation whose components run their init.
func (c Component) Wiring() Component {
	c.Init = nil
	return c
}

// WorkspaceTypePatch is what a component adds to a WorkspaceType that another
// tree defines. Everything is appended; what the type has already is kept.
type WorkspaceTypePatch struct {
	// Extend are types added to spec.extend.with: the workspaces of the
	// type get their initializers and terminators.
	Extend []TypeReference
	// DefaultAPIBindings are exports added to spec.defaultAPIBindings.
	DefaultAPIBindings []ExportReference
	// AuthenticationConfigurations are names added to
	// spec.authenticationConfigurations.
	AuthenticationConfigurations []string
}

// TypeReference names a WorkspaceType.
type TypeReference struct {
	Name, Path string
}

// ExportReference names an APIExport.
type ExportReference struct {
	Export, Path string
}

// SystemWorkspace is the workspace that holds the APIExports of the
// Platform Mesh components.
const SystemWorkspace = RootWorkspace + ":platform-mesh-system"

// Schema returns the name of the APIResourceSchema with which the APIExport
// export of the component serves resource, such as
// "v250704-6d57f16.contentconfigurations.ui.platform-mesh.io". The name
// changes whenever the API does, so read it here instead of copying it.
func (c Component) Schema(export, resource string) (string, error) {
	var name string
	err := Walk(Union(c.Base, c.Manifests, c.Init), ".", RootWorkspace, nil, func(_, _ string, obj *unstructured.Unstructured) error {
		if obj.GetKind() != "APIExport" || obj.GetName() != export {
			return nil
		}
		resources, _, _ := unstructured.NestedSlice(obj.Object, "spec", "resources")
		for _, r := range resources {
			if m, ok := r.(map[string]any); ok && m["name"] == resource {
				name, _ = m["schema"].(string)
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if name == "" {
		return "", fmt.Errorf("component %s: the APIExport %s does not serve %s", c.Name, export, resource)
	}
	return name, nil
}

const (
	workspaceTypeKind       = "WorkspaceType"
	workspaceTypeAPIVersion = "tenancy.kcp.io/v1alpha1"
)

// Compose returns the manifest tree of a platform with components: the
// platform tree, the Base of every component, and for the components
// enabled says are switched on their Manifests, Init and WorkspaceTypes
// patches. A nil enabled switches every component on.
//
// With the Init in it the tree is a whole installation, for an installer
// that does everything itself. Where the components run their init, compose
// their Wiring.
//
// The WorkspaceTypes are patched in the tree itself, so whoever reads the
// result sees the types as they are applied.
func Compose(platform fs.FS, components []Component, enabled func(name string) bool) (fs.FS, error) {
	layers := []fs.FS{platform}
	patches := map[string][]WorkspaceTypePatch{}
	for _, c := range components {
		layers = append(layers, c.Base)
		if enabled != nil && !enabled(c.Name) {
			continue
		}
		layers = append(layers, c.Manifests, c.Init)
		for name, patch := range c.WorkspaceTypes {
			patches[name] = append(patches[name], patch)
		}
	}
	tree := Union(layers...)
	if len(patches) == 0 {
		return tree, nil
	}

	patched := memFS{}
	err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".yaml") {
			return err
		}
		raw, err := fs.ReadFile(tree, p)
		if err != nil {
			return err
		}
		obj := map[string]any{}
		// A file that is not plain YAML is a template: no WorkspaceType a
		// component patches is one.
		if err := yaml.Unmarshal(raw, &obj); err != nil {
			return nil //nolint:nilerr // see above
		}
		u := &unstructured.Unstructured{Object: obj}
		if u.GetKind() != workspaceTypeKind || u.GetAPIVersion() != workspaceTypeAPIVersion {
			return nil
		}
		todo, ok := patches[u.GetName()]
		if !ok {
			return nil
		}
		for _, patch := range todo {
			if err := patch.apply(u); err != nil {
				return fmt.Errorf("%s: %w", p, err)
			}
		}
		out, err := yaml.Marshal(u.Object)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		patched[p] = out
		delete(patches, u.GetName())
		return nil
	})
	if err != nil {
		return nil, err
	}
	for name := range patches {
		return nil, fmt.Errorf("a component patches the WorkspaceType %q, which no tree defines", name)
	}
	return Union(tree, patched), nil
}

func (p WorkspaceTypePatch) apply(wst *unstructured.Unstructured) error {
	if len(p.Extend) > 0 {
		refs := make([]map[string]any, 0, len(p.Extend))
		for _, ref := range p.Extend {
			refs = append(refs, map[string]any{"name": ref.Name, "path": ref.Path})
		}
		if err := appendMissing(wst, refs, "spec", "extend", "with"); err != nil {
			return err
		}
	}
	if len(p.DefaultAPIBindings) > 0 {
		refs := make([]map[string]any, 0, len(p.DefaultAPIBindings))
		for _, ref := range p.DefaultAPIBindings {
			refs = append(refs, map[string]any{"export": ref.Export, "path": ref.Path})
		}
		if err := appendMissing(wst, refs, "spec", "defaultAPIBindings"); err != nil {
			return err
		}
	}
	if len(p.AuthenticationConfigurations) > 0 {
		refs := make([]map[string]any, 0, len(p.AuthenticationConfigurations))
		for _, name := range p.AuthenticationConfigurations {
			refs = append(refs, map[string]any{"name": name})
		}
		if err := appendMissing(wst, refs, "spec", "authenticationConfigurations"); err != nil {
			return err
		}
	}
	return nil
}

// appendMissing appends the items the list at fields does not hold yet.
func appendMissing(obj *unstructured.Unstructured, items []map[string]any, fields ...string) error {
	list, _, err := unstructured.NestedSlice(obj.Object, fields...)
	if err != nil {
		return fmt.Errorf("%s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	for _, item := range items {
		if !containsMap(list, item) {
			list = append(list, any(item))
		}
	}
	return unstructured.SetNestedSlice(obj.Object, list, fields...)
}

func containsMap(list []any, want map[string]any) bool {
	for _, have := range list {
		m, ok := have.(map[string]any)
		if !ok || len(m) != len(want) {
			continue
		}
		same := true
		for k, v := range want {
			if m[k] != v {
				same = false
				break
			}
		}
		if same {
			return true
		}
	}
	return false
}
