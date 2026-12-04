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
	"maps"
	"slices"
	"strings"

	"go.platform-mesh.io/platform-mesh/tests/framework/steps"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// Steps about the APIBindings a workspace of Platform Mesh gets without
// anyone asking: the APIs of its WorkspaceType. The account and org types
// (apis/static-assets/kcp/02-root) list them in defaultAPIBindings, and kcp
// binds them when the workspace is created. A release that adds an API to a
// type gives it to new workspaces for free; the workspaces of the release
// before only get it if the upgrade retrofits them, by a migration step of
// platform-mesh-operator (pkg/migrations) or by kcp itself where a type sets
// defaultAPIBindingLifecycle Maintain.
func validateDefaultBindings(path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, path)
		if err != nil {
			return err
		}
		lc := &kcpcorev1alpha1.LogicalCluster{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, lc); err != nil {
			return fmt.Errorf("logical cluster of %s: %w", path, err)
		}
		typePath, ok := lc.Annotations[kcptenancyv1alpha1.LogicalClusterTypeAnnotationKey]
		if !ok {
			return steps.Terminal("workspace %s does not say which type it is of (annotation %s)", path, kcptenancyv1alpha1.LogicalClusterTypeAnnotationKey)
		}
		want, err := defaultBindings(ctx, env, typePath)
		if err != nil {
			return err
		}
		bindings := &kcpapisv1alpha2.APIBindingList{}
		if err := cl.List(ctx, bindings); err != nil {
			return fmt.Errorf("listing APIBindings in %s: %w", path, err)
		}
		var missing, unbound []string
		for _, ref := range slices.SortedFunc(maps.Keys(want), compareExportRefs) {
			export := fmt.Sprintf("%s:%s (default of %s)", ref.Path, ref.Export, want[ref])
			binding := bindingOf(bindings, ref)
			switch {
			case binding == nil:
				missing = append(missing, export)
			case binding.Status.Phase != kcpapisv1alpha2.APIBindingPhaseBound:
				unbound = append(unbound, fmt.Sprintf("%s is %q", export, binding.Status.Phase))
			}
		}
		if len(missing) != 0 || len(unbound) != 0 {
			return fmt.Errorf("workspace %s of type %s: %w: missing %v, not bound %v", path, typePath, wait.ErrNotReady, missing, unbound)
		}
		return nil
	}
}

// defaultBindings resolves the WorkspaceType at typePath, "<workspace>:<name>"
// as the logical cluster's type annotation has it, and the types it extends,
// transitively, to the exports they bind by default: each with the type that
// declares it, the nearest one when several do. A reference without a path
// means the workspace of the type, as in kcp.
func defaultBindings(ctx context.Context, env Environment, typePath string) (map[kcptenancyv1alpha1.APIExportReference]string, error) {
	found := map[kcptenancyv1alpha1.APIExportReference]string{}
	seen := map[string]bool{}
	var visit func(typePath string) error
	visit = func(typePath string) error {
		if seen[typePath] {
			return nil
		}
		seen[typePath] = true
		i := strings.LastIndex(typePath, ":")
		if i < 0 {
			return steps.Terminal("workspace type %q is not <workspace>:<name>", typePath)
		}
		wsPath, name := typePath[:i], typePath[i+1:]
		cl, err := adminClient(ctx, env, wsPath)
		if err != nil {
			return err
		}
		wt := &kcptenancyv1alpha1.WorkspaceType{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, wt); err != nil {
			return fmt.Errorf("workspace type %s: %w", typePath, err)
		}
		for _, ref := range wt.Spec.DefaultAPIBindings {
			if ref.Path == "" {
				ref.Path = wsPath
			}
			if _, ok := found[ref]; !ok {
				found[ref] = typePath
			}
		}
		for _, ext := range wt.Spec.Extend.With {
			extPath := ext.Path
			if extPath == "" {
				extPath = wsPath
			}
			if err := visit(extPath + ":" + string(ext.Name)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(typePath); err != nil {
		return nil, err
	}
	return found, nil
}

// bindingOf returns the APIBinding of the list that binds the export, or nil.
func bindingOf(bindings *kcpapisv1alpha2.APIBindingList, ref kcptenancyv1alpha1.APIExportReference) *kcpapisv1alpha2.APIBinding {
	for i := range bindings.Items {
		export := bindings.Items[i].Spec.Reference.Export
		if export != nil && export.Path == ref.Path && export.Name == ref.Export {
			return &bindings.Items[i]
		}
	}
	return nil
}

func compareExportRefs(a, b kcptenancyv1alpha1.APIExportReference) int {
	if c := strings.Compare(a.Path, b.Path); c != 0 {
		return c
	}
	return strings.Compare(a.Export, b.Export)
}
