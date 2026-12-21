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

// Package kcp installs the APIExport used by the kube APIExportPolicy reconciler.
package kcp

import (
	"context"
	"fmt"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

// PolicyVerbs is the access needed through apiexports/content. The export
// claims only APIExportPolicies. kcp also applies that claim to status patches.
func PolicyVerbs() []string { return []string{"get", "list", "watch", "patch"} }

// EnsurePolicyExport installs a claims-only view of the existing policy API in
// the two platform workspaces that bind the system export.
func EnsurePolicyExport(ctx context.Context, system, orgs ctrlruntimeclient.Client, publisher string) error {
	var source kcpapisv1alpha2.APIExport
	if err := system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "system.platform-mesh.io"}, &source); err != nil {
		return fmt.Errorf("getting policy API identity: %w", err)
	}
	if source.Status.IdentityHash == "" {
		return fmt.Errorf("waiting for the policy API identity")
	}
	claim := kcpapisv1alpha2.PermissionClaim{
		GroupResource: kcpapisv1alpha2.GroupResource{Group: pmcorev1alpha1.GroupName, Resource: "apiexportpolicies"},
		IdentityHash:  source.Status.IdentityHash,
		Verbs:         PolicyVerbs(),
	}
	export := &kcpapisv1alpha2.APIExport{ObjectMeta: metav1.ObjectMeta{Name: pmauthorization.PolicyExportName}}
	if _, err := controllerutil.CreateOrPatch(ctx, system, export, func() error {
		export.Spec.PermissionClaims = []kcpapisv1alpha2.PermissionClaim{claim}
		return nil
	}); err != nil {
		return fmt.Errorf("publishing the authorization policy export: %w", err)
	}
	slice := &kcpapisv1alpha1.APIExportEndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: export.Name}}
	if _, err := controllerutil.CreateOrPatch(ctx, system, slice, func() error {
		slice.Spec.APIExport = kcpapisv1alpha1.ExportBindingReference{Name: export.Name, Path: publisher}
		return nil
	}); err != nil {
		return fmt.Errorf("publishing the authorization policy endpoint slice: %w", err)
	}
	for _, workspace := range []ctrlruntimeclient.Client{system, orgs} {
		binding := &kcpapisv1alpha2.APIBinding{ObjectMeta: metav1.ObjectMeta{Name: export.Name}}
		if _, err := controllerutil.CreateOrPatch(ctx, workspace, binding, func() error {
			binding.Spec.Reference.Export = &kcpapisv1alpha2.ExportBindingReference{Name: export.Name, Path: publisher}
			binding.Spec.PermissionClaims = []kcpapisv1alpha2.AcceptablePermissionClaim{{
				ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{
					PermissionClaim: claim, Selector: kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true},
				},
				State: kcpapisv1alpha2.ClaimAccepted,
			}}
			return nil
		}); err != nil {
			return fmt.Errorf("binding the authorization policy export: %w", err)
		}
	}
	return nil
}
