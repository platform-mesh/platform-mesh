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

package migrations

import (
	"context"
	"errors"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	gcerrors "go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// bindingsEnrolment hands the workspaces that exist over to the APIBindingRule
// controller: it binds bindings.core.platform-mesh.io, with the claims of the
// export accepted, into every organization and account workspace and every
// provider workspace. New workspaces get that APIBinding from the controller's
// initializer, root:orgs and root:providers from the kcp manifests; workspaces
// from before the controller have neither.
// Safe to remove once every environment has reconciled past this change.
type bindingsEnrolment struct{}

func (bindingsEnrolment) Name() string { return "bindings-enrolment" }

func (m bindingsEnrolment) Run(ctx context.Context, deps Deps) error {
	systemClient, err := deps.KcpHelper.NewKcpClient(deps.Config, platformMeshSystemPath)
	if err != nil {
		return gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", platformMeshSystemPath)
	}
	export := &unstructured.Unstructured{}
	export.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIExport"})
	if err := systemClient.Get(ctx, types.NamespacedName{Name: pmcorev1alpha1.BindingsExportName}, export); err != nil {
		if isAPINotServed(err) {
			// Nothing manages the bindings of this installation.
			return nil
		}
		return gcerrors.Wrap(err, "Failed to get APIExport %s in %s", pmcorev1alpha1.BindingsExportName, platformMeshSystemPath)
	}

	// Organizations and their accounts at any depth, then the provider
	// workspaces, `system` included. A workspace that fails does not keep the
	// others from being enrolled.
	var errs []error
	for _, root := range []struct {
		path    string
		recurse bool
	}{
		{path: orgsPath, recurse: true},
		{path: providersPath, recurse: false},
	} {
		client, err := deps.KcpHelper.NewKcpClient(deps.Config, root.path)
		if err != nil {
			errs = append(errs, gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", root.path))
			continue
		}
		errs = append(errs, forEachReadyWorkspaceBelow(ctx, deps, root.path, client, root.recurse, enrolWorkspace)...)
	}
	if len(errs) > 0 {
		return gcerrors.Wrap(errors.Join(errs...), "Failed to enrol %d workspace(s) with %s", len(errs), pmcorev1alpha1.BindingsExportName)
	}
	return nil
}

// forEachReadyWorkspaceBelow calls visit for every Ready workspace below the
// workspace at path that is not being deleted: its children and, with recurse,
// their descendants. It carries on after a failure and returns every error.
func forEachReadyWorkspaceBelow(
	ctx context.Context, deps Deps, path string, client ctrlruntimeclient.Client, recurse bool,
	visit func(ctx context.Context, path string, client ctrlruntimeclient.Client) error,
) []error {
	var children kcptenancyv1alpha1.WorkspaceList
	if err := client.List(ctx, &children); err != nil {
		return []error{gcerrors.Wrap(err, "Failed to list workspaces in %s", path)}
	}

	var errs []error
	for i := range children.Items {
		child := &children.Items[i]
		if child.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady || !child.DeletionTimestamp.IsZero() {
			continue
		}
		childPath := path + ":" + child.Name
		childClient, err := deps.KcpHelper.NewKcpClient(deps.Config, childPath)
		if err != nil {
			errs = append(errs, gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", childPath))
			continue
		}
		if err := visit(ctx, childPath, childClient); err != nil {
			errs = append(errs, err)
		}
		if recurse {
			errs = append(errs, forEachReadyWorkspaceBelow(ctx, deps, childPath, childClient, recurse, visit)...)
		}
	}
	return errs
}

// enrolWorkspace binds bindings.core.platform-mesh.io into the workspace of
// client unless an APIBinding to that export is there already, whatever its
// name. An APIBinding that is there is not touched: applying a binding with
// permission claims again bumps its generation and wakes everything that
// watches it.
func enrolWorkspace(ctx context.Context, path string, client ctrlruntimeclient.Client) error {
	bindings := &unstructured.UnstructuredList{}
	bindings.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIBindingList"})
	if err := client.List(ctx, bindings); err != nil {
		return gcerrors.Wrap(err, "Failed to list APIBindings in %s", path)
	}
	for i := range bindings.Items {
		if bindsExport(&bindings.Items[i], pmcorev1alpha1.BindingsExportName) {
			return nil
		}
	}

	binding := &unstructured.Unstructured{}
	binding.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIBinding"})
	binding.SetName(pmcorev1alpha1.BindingsExportName)
	if err := unstructured.SetNestedMap(binding.Object, map[string]any{
		"reference": map[string]any{
			"export": map[string]any{"name": pmcorev1alpha1.BindingsExportName, "path": platformMeshSystemPath},
		},
		"permissionClaims": bindingsExportClaims(),
	}, "spec"); err != nil {
		return gcerrors.Wrap(err, "Failed to build %s binding for %s", pmcorev1alpha1.BindingsExportName, path)
	}
	// Create, not apply: an APIBinding of that name that binds something else
	// is reported, never overwritten.
	if err := client.Create(ctx, binding); err != nil {
		return gcerrors.Wrap(err, "Failed to bind %s in %s", pmcorev1alpha1.BindingsExportName, path)
	}

	logger.LoadLoggerFromContext(ctx).ChildLogger("migration", bindingsEnrolment{}.Name()).
		Info().Str("workspace", path).Msg("Enrolled workspace with the APIBindingRule controller")
	return nil
}

// bindingsExportClaims accepts the permission claims of
// bindings.core.platform-mesh.io: the controller writes the APIBindings of the
// workspace and reads its LogicalCluster.
func bindingsExportClaims() []any {
	return []any{
		map[string]any{
			"group":    "apis.kcp.io",
			"resource": "apibindings",
			"selector": map[string]any{"matchAll": true},
			"verbs":    []any{"*"},
			"state":    "Accepted",
		},
		map[string]any{
			"group":    "core.kcp.io",
			"resource": "logicalclusters",
			"selector": map[string]any{"matchAll": true},
			"verbs":    []any{"get", "list", "watch"},
			"state":    "Accepted",
		},
	}
}
