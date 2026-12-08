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

package authz

import (
	"context"
	"fmt"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// RoleName names the ClusterRole holding a role's rules in an account
// workspace. Assignments for the same role share it.
func RoleName(role string) string { return "platform-mesh:authz-poc:" + role }

// ManagedLabel marks the RBAC objects the projector owns. The authorization
// export claims ClusterRoles and ClusterRoleBindings with this label only: the
// projector cannot see or write any other RBAC object.
const ManagedLabel = "authorization.platform-mesh.io/managed"

func managedLabels() map[string]string { return map[string]string{ManagedLabel: "true"} }

// RBAC writes native permissions in the workspace addressed by Client.
type RBAC struct{ Client ctrlruntimeclient.Client }

// ApplyRoleAssignment refreshes the shared ClusterRole and the assignment's binding.
// Revoking an assignment deletes its binding.
func (b *RBAC) ApplyRoleAssignment(ctx context.Context, g *pmauthorizationv1alpha1.RoleAssignment, catalog Catalog) error {
	if err := validateRoleAssignment(g); err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "authz-poc-" + string(g.UID)}}
	if !g.DeletionTimestamp.IsZero() {
		if err := b.Client.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return nil
	}
	if err := b.EnsureRole(ctx, g.Spec.RoleRef, catalog); err != nil {
		return err
	}
	return b.bind(ctx, binding, RoleName(g.Spec.RoleRef), g.Spec.Subject.Name)
}

// EnsureRole writes the ClusterRole of a role with the catalog's rules.
func (b *RBAC) EnsureRole(ctx context.Context, role string, catalog Catalog) error {
	clusterRole := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: RoleName(role)}}
	_, err := controllerutil.CreateOrUpdate(ctx, b.Client, clusterRole, func() error {
		clusterRole.Labels = managedLabels()
		clusterRole.Rules = catalog.Rules[role]
		return nil
	})
	return err
}

func (b *RBAC) bind(ctx context.Context, binding *rbacv1.ClusterRoleBinding, role, user string) error {
	_, err := controllerutil.CreateOrUpdate(ctx, b.Client, binding, func() error {
		binding.Labels = managedLabels()
		binding.Subjects = []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: user}}
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role}
		return nil
	})
	return err
}

// accountVerbs mirror the core module's relations on the account object
// itself: get, update and patch need member, delete needs owner.
var accountVerbs = map[string][]string{
	member: {"get", "update", "patch"},
	owner:  {"get", "update", "patch", "delete"},
}

// ApplyAccount binds an assignment to the named Account in its parent workspace.
func (b *RBAC) ApplyAccount(ctx context.Context, g *pmauthorizationv1alpha1.RoleAssignment, account string) error {
	if err := validateRoleAssignment(g); err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "authz-poc-" + string(g.UID)}}
	if !g.DeletionTimestamp.IsZero() {
		if err := b.Client.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return nil
	}
	if account == "" {
		return fmt.Errorf("account name is required for parent workspace projection")
	}
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: RoleName(g.Spec.RoleRef) + ":account:" + account}}
	if _, err := controllerutil.CreateOrUpdate(ctx, b.Client, role, func() error {
		role.Labels = managedLabels()
		role.Rules = []rbacv1.PolicyRule{
			{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
			{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, ResourceNames: []string{account}, Verbs: accountVerbs[g.Spec.RoleRef]}}
		return nil
	}); err != nil {
		return err
	}
	return b.bind(ctx, binding, role.Name, g.Spec.Subject.Name)
}
