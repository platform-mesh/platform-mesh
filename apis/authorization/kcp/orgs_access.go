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
	"context"
	"fmt"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// OrgsAccessName names the ClusterRole and the ClusterRoleBinding that open
// the orgs workspace to authenticated users. They carry no managed label: they
// are not a role assignment on an account.
const OrgsAccessName = "platform-mesh:orgs:authenticated"

// EnsureOrgsAccess lets every authenticated user create and see organizations.
// It is the kube counterpart of the orgs Store of the pm-openfga-operator,
// which is not installed with that backend.
func EnsureOrgsAccess(ctx context.Context, orgs ctrlruntimeclient.Client) error {
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: OrgsAccessName}}
	if _, err := controllerutil.CreateOrPatch(ctx, orgs, role, func() error {
		role.Rules = []rbacv1.PolicyRule{
			// kcp asks for this before it evaluates any other rule in a workspace.
			{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
			{APIGroups: []string{pmcorev1alpha1.GroupName}, Resources: []string{"accounts"}, Verbs: []string{"create", "get", "list", "watch"}},
		}
		return nil
	}); err != nil {
		return fmt.Errorf("ensuring the ClusterRole for the orgs workspace: %w", err)
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: OrgsAccessName}}
	if _, err := controllerutil.CreateOrPatch(ctx, orgs, binding, func() error {
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: OrgsAccessName}
		binding.Subjects = []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.GroupKind, Name: "system:authenticated"}}
		return nil
	}); err != nil {
		return fmt.Errorf("ensuring the ClusterRoleBinding for the orgs workspace: %w", err)
	}
	return nil
}
