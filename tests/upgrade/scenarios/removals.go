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

package scenarios

import (
	"context"
	"fmt"
	"strings"

	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// The removals scenario: what earlier releases applied to kcp and the
// manifests no longer hold. Applying the manifests only creates and
// updates, so the installers delete these after applying them
// (kcpmanifests.Removed, kcpmanifests.SupersededSchemas).
//
// Seed brings back what 26.10 left behind, as an installation that came
// from 26.10 has it: the security WorkspaceType and the CRDs of the kcp
// init-agent. After the upgrade they are gone, and so is every
// APIResourceSchema a newer version replaced, and so are the openfga and
// keycloak WorkspaceTypes, once the components work for the Accounts and no
// workspace carries their stamps. The type of root:providers stays, and a
// provider workspace is still created there after the upgrade.
//
// The objects are in manifests/removed-*.yaml.
const (
	removedRootManifest           = "removed-root.yaml"
	removedSystemManifest         = "removed-platform-mesh-system.yaml"
	removedComponentTypesManifest = "removed-component-types.yaml"

	rootPath   = "root"
	systemPath = "root:platform-mesh-system"

	// removalsWorkspace is the suffix of the provider workspace After
	// creates and deletes in root:providers.
	removalsWorkspace = "-removals"
)

// Removals is the removals scenario.
func Removals() Scenario {
	return Scenario{
		Name: "removals",

		// ORDER MATTERS little: the leftovers are independent of each other.
		Seed: []Step{
			{Name: "leftovers of 26.10 in root", Run: seedManifest(rootPath, removedRootManifest)},
			{Name: "leftovers of 26.10 in root:platform-mesh-system", Run: seedManifest(systemPath, removedSystemManifest)},
		},

		// The leftovers are not checked here: the release may delete them
		// already, and Validate must hold before the upgrade and after it.
		Validate: []Step{
			{Name: "the type of root:providers exists", Run: validateWorkspaceTypeExists(rootPath, "providers")},
		},

		// ORDER MATTERS. The provider workspace is deleted after it was
		// created, so that Validate holds afterwards.
		After: []Step{
			{Name: "leftovers of 26.10 in root are gone", Run: gone(rootPath, removedRootManifest)},
			{Name: "leftovers of 26.10 in root:platform-mesh-system are gone", Run: gone(systemPath, removedSystemManifest)},
			// The component initializer types go last, once every Account
			// holds the components' finalizers and the migration took the
			// stamps off their workspaces.
			{Name: "the component WorkspaceTypes are gone", Run: gone(rootPath, removedComponentTypesManifest)},
			{Name: "no superseded APIResourceSchemas", Run: noSupersededSchemas()},
			{Name: "provider workspace in root:providers", Run: createProviderWorkspace()},
			{Name: "delete the provider workspace", Run: deleteProviderWorkspace()},
		},
	}
}

// validateWorkspaceTypeExists: the WorkspaceType of the Workspace name in
// the workspace at path exists.
func validateWorkspaceTypeExists(path, name string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, path)
		if err != nil {
			return err
		}
		ws := &kcptenancyv1alpha1.Workspace{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, ws); err != nil {
			return fmt.Errorf("getting Workspace %s: %w", name, err)
		}
		if ws.Spec.Type == nil {
			return fmt.Errorf("workspace %s has no type", name)
		}
		typeClient, err := adminClient(ctx, env, ws.Spec.Type.Path)
		if err != nil {
			return err
		}
		wst := &kcptenancyv1alpha1.WorkspaceType{}
		if err := typeClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: string(ws.Spec.Type.Name)}, wst); err != nil {
			return fmt.Errorf("WorkspaceType %s:%s of workspace %s: %w", ws.Spec.Type.Path, ws.Spec.Type.Name, name, err)
		}
		return nil
	}
}

// gone: none of the objects of the manifest are in the workspace at path.
func gone(path, name string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, path)
		if err != nil {
			return err
		}
		objects, err := manifest(name)
		if err != nil {
			return err
		}
		for _, want := range objects {
			got := &unstructured.Unstructured{}
			got.SetGroupVersionKind(want.GroupVersionKind())
			if err := wait.CheckGone(cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(want), got), want.GetKind()+" "+want.GetName()); err != nil {
				return err
			}
		}
		return nil
	}
}

// noSupersededSchemas: in root:platform-mesh-system, no APIResourceSchema of
// Platform Mesh is left that an APIExport served before it moved on to a
// newer version of the resource.
func noSupersededSchemas() stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, kcpmanifests.SupersededSchemas.Workspace)
		if err != nil {
			return err
		}
		exports := &unstructured.UnstructuredList{}
		exports.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIExportList"})
		if err := cl.List(ctx, exports); err != nil {
			return err
		}
		served := map[string]bool{}
		for _, export := range exports.Items {
			resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
			for _, r := range resources {
				if m, ok := r.(map[string]any); ok {
					if name, ok := m["schema"].(string); ok {
						served[name] = true
					}
				}
			}
		}
		schemas := &unstructured.UnstructuredList{}
		schemas.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha1", Kind: "APIResourceSchemaList"})
		if err := cl.List(ctx, schemas); err != nil {
			return err
		}
		resource := func(name string) string { _, r, _ := strings.Cut(name, "."); return r }
		servedSince := map[string]metav1.Time{}
		for _, s := range schemas.Items {
			if served[s.GetName()] {
				servedSince[resource(s.GetName())] = s.GetCreationTimestamp()
			}
		}
		var left []string
		for _, s := range schemas.Items {
			since, ok := servedSince[resource(s.GetName())]
			created := s.GetCreationTimestamp()
			if kcpmanifests.SupersededSchemas.Name.MatchString(s.GetName()) && !served[s.GetName()] && ok && created.Before(&since) {
				left = append(left, s.GetName())
			}
		}
		if len(left) > 0 {
			return fmt.Errorf("superseded APIResourceSchemas left: %v", left)
		}
		return nil
	}
}

// createProviderWorkspace creates a provider workspace in root:providers,
// a copy of the provider scenario's, and returns an error until it is
// Ready.
func createProviderWorkspace() stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, providersPath)
		if err != nil {
			return err
		}
		if err := createCopy(ctx, cl, "provider-workspace.yaml", removalsWorkspace); err != nil {
			return err
		}
		obj, err := copyOf("provider-workspace.yaml", removalsWorkspace)
		if err != nil {
			return err
		}
		return wait.CheckWorkspaceReady(ctx, cl, obj.GetName())
	}
}

// deleteProviderWorkspace deletes the workspace createProviderWorkspace
// created, and returns an error until it is gone.
func deleteProviderWorkspace() stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, providersPath)
		if err != nil {
			return err
		}
		return deleteCopy(ctx, cl, "provider-workspace.yaml", removalsWorkspace)
	}
}
