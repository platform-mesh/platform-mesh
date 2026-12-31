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
	"fmt"
	"slices"
	"strings"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// authorizationBindings installs the default authorization export binding in
// workspaces created before it was added to their WorkspaceTypes. The role
// assignments of such a workspace are copied out of OpenFGA first, see
// importRoles.
type authorizationBindings struct{}

func (authorizationBindings) Name() string { return "authorization-bindings" }

func (authorizationBindings) Run(ctx context.Context, deps Deps) error {
	system, err := deps.KcpHelper.NewKcpClient(deps.Config, platformMeshSystemPath)
	if err != nil {
		return err
	}
	var export kcpapisv1alpha2.APIExport
	if err := system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: pmauthorization.GroupName}, &export); err != nil {
		return fmt.Errorf("getting authorization APIExport: %w", err)
	}

	var claims []kcpapisv1alpha2.AcceptablePermissionClaim
	for _, claim := range export.Spec.PermissionClaims {
		if claim.DefaultSelector == nil || claim.DefaultSelector.MatchLabels[pmauthorization.ManagedLabel] != "true" || claim.DefaultSelector.MatchAll {
			return fmt.Errorf("authorization APIExport claim %s lacks the managed label selector", claim.Resource)
		}
		claims = append(claims, kcpapisv1alpha2.AcceptablePermissionClaim{
			ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{
				PermissionClaim: claim,
				Selector:        *claim.DefaultSelector.DeepCopy(),
			},
			State: kcpapisv1alpha2.ClaimAccepted,
		})
	}

	if err := bindAuthorizationTree(ctx, deps, orgsPath, true, true, claims); err != nil {
		return err
	}
	return bindAuthorizationTree(ctx, deps, providersPath, false, false, claims)
}

func bindAuthorizationTree(ctx context.Context, deps Deps, path string, bindRoot, recursive bool, claims []kcpapisv1alpha2.AcceptablePermissionClaim) error {
	workspace, err := deps.KcpHelper.NewKcpClient(deps.Config, path)
	if err != nil {
		return err
	}
	if bindRoot {
		bound, err := hasAuthorizationBinding(ctx, workspace)
		if err != nil {
			return err
		}
		if deps.OpenFGA != nil && strings.HasPrefix(path, orgsPath+":") {
			if !bound {
				if err := importRoles(ctx, deps, path, workspace); err != nil {
					return fmt.Errorf("importing the roles of %s: %w", path, err)
				}
			}
			if !strings.Contains(strings.TrimPrefix(path, orgsPath+":"), ":") {
				if err := releaseCreatorTuples(ctx, deps, path, workspace); err != nil {
					return err
				}
			}
		}
		if err := ensureAuthorizationBinding(ctx, workspace, claims); err != nil {
			return fmt.Errorf("binding authorization APIExport in %s: %w", path, err)
		}
	}
	var children kcptenancyv1alpha1.WorkspaceList
	if err := workspace.List(ctx, &children); err != nil {
		return fmt.Errorf("listing workspaces in %s: %w", path, err)
	}
	for i := range children.Items {
		child := &children.Items[i]
		if !child.DeletionTimestamp.IsZero() {
			continue
		}
		// The WorkspaceType initializer owns the bindings until the workspace is
		// ready. One that started before the type had the binding ends without.
		if child.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady {
			if deps.Recheck != nil {
				deps.Recheck()
			}
			continue
		}
		childPath := path + ":" + child.Name
		if recursive {
			if err := bindAuthorizationTree(ctx, deps, childPath, true, true, claims); err != nil {
				return err
			}
			continue
		}
		if child.Name == providersSystemName {
			continue
		}
		provider, err := deps.KcpHelper.NewKcpClient(deps.Config, childPath)
		if err != nil {
			return err
		}
		if err := ensureAuthorizationBinding(ctx, provider, claims); err != nil {
			return fmt.Errorf("binding authorization APIExport in %s: %w", childPath, err)
		}
	}
	return nil
}

func hasAuthorizationBinding(ctx context.Context, c ctrlruntimeclient.Client) (bool, error) {
	var bindings kcpapisv1alpha2.APIBindingList
	if err := c.List(ctx, &bindings); err != nil {
		return false, err
	}
	return slices.ContainsFunc(bindings.Items, func(binding kcpapisv1alpha2.APIBinding) bool {
		ref := binding.Spec.Reference.Export
		return ref != nil && ref.Name == pmauthorization.GroupName && ref.Path == platformMeshSystemPath
	}), nil
}

func ensureAuthorizationBinding(ctx context.Context, c ctrlruntimeclient.Client, claims []kcpapisv1alpha2.AcceptablePermissionClaim) error {
	if bound, err := hasAuthorizationBinding(ctx, c); err != nil || bound {
		return err
	}
	binding := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: pmauthorization.GroupName},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{Name: pmauthorization.GroupName, Path: platformMeshSystemPath},
			},
			PermissionClaims: claims,
		},
	}
	if err := c.Create(ctx, binding); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return err
		}
		// Another initializer may have created the binding after the list.
		if err := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding); err != nil {
			return err
		}
		ref := binding.Spec.Reference.Export
		if ref == nil || ref.Name != pmauthorization.GroupName || ref.Path != platformMeshSystemPath {
			return fmt.Errorf("an APIBinding named %q already references a different export", pmauthorization.GroupName)
		}
	}
	return nil
}
