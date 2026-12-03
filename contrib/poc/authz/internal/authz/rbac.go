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
	"errors"
	"fmt"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// Finalizer protects the lifetime of projected permissions.
const Finalizer = pmcorev1alpha1.AuthorizationGrantFinalizer

// ErrUnsupportedCapability marks terminal intent rejection rather than a failed backend operation.
var ErrUnsupportedCapability = errors.New("UnsupportedCapability")

// Rules is the entire portable PoC role catalog, shared with iam-service:
// member reads the account and its members; owner also writes the example
// provider API, manages child accounts and manages grants. Neither role
// grants RBAC or secret access, so an owner cannot exceed the catalog.
func Rules(role string) ([]rbacv1.PolicyRule, error) {
	if role != pmcorev1alpha1.AuthorizationGrantRoleOwner && role != pmcorev1alpha1.AuthorizationGrantRoleMember {
		return nil, fmt.Errorf("unsupported role %q", role)
	}
	read := []string{"get", "list", "watch"}
	rules := []rbacv1.PolicyRule{
		{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"selfsubjectaccessreviews"}, Verbs: []string{"create"}},
		{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts", "accountinfos", "authorizationgrants"}, Verbs: read},
		{APIGroups: []string{"orchestrate.platform-mesh.io"}, Resources: []string{"httpbins"}, Verbs: read},
		// iam-service authorizes its GraphQL operations with these custom verbs.
		{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"get_iam_roles", "get_iam_users"}},
	}
	if role == pmcorev1alpha1.AuthorizationGrantRoleOwner {
		write := []string{"create", "update", "patch", "delete"}
		rules = append(rules,
			rbacv1.PolicyRule{APIGroups: []string{"orchestrate.platform-mesh.io"}, Resources: []string{"httpbins"}, Verbs: write},
			rbacv1.PolicyRule{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts", "authorizationgrants"}, Verbs: write},
			rbacv1.PolicyRule{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"manage_iam_roles"}},
		)
	}
	return rules, nil
}

// Validate rejects unsupported or unpersisted grant forms before projection.
func Validate(g *pmcorev1alpha1.AuthorizationGrant) error {
	if g.UID == "" {
		return fmt.Errorf("grant must be persisted before projection")
	}
	if g.Spec.Subject.Kind != "User" || g.Spec.Subject.Name == "" {
		return fmt.Errorf("only a non-empty canonical User is supported")
	}
	_, err := Rules(g.Spec.RoleRef)
	return err
}

// RBAC writes one binding and role per grant UID in the grant's workspace.
// This preserves overlapping grants without deleting another owner's permission.
// Native RBAC has no workspace hierarchy, so both roles are local.
type RBAC struct{ Client ctrlruntimeclient.Client }

// Apply creates the grant's native projection, or removes it once the grant
// is being deleted.
func (b *RBAC) Apply(ctx context.Context, g *pmcorev1alpha1.AuthorizationGrant) error {
	if err := Validate(g); err != nil {
		return err
	}

	name := "authz-poc-" + string(g.UID)
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name}}
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if !g.DeletionTimestamp.IsZero() {
		for _, obj := range []ctrlruntimeclient.Object{binding, role} {
			if err := b.Client.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
		return nil
	}
	rules, _ := Rules(g.Spec.RoleRef)
	if _, err := controllerutil.CreateOrUpdate(ctx, b.Client, role, func() error { role.Rules = rules; return nil }); err != nil {
		return err
	}
	_, err := controllerutil.CreateOrUpdate(ctx, b.Client, binding, func() error {
		binding.Subjects = []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: g.Spec.Subject.Name}}
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
		return nil
	})
	return err
}

// RoleName names the ClusterRole holding a role's rules in an account
// workspace. Assignments for the same role share it.
func RoleName(role string) string { return "platform-mesh:authz-poc:" + role }

// ManagedByLabel marks the RBAC objects the projector owns.
const ManagedByLabel = "authz.platform-mesh.io/managed-by"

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
		clusterRole.Labels = map[string]string{ManagedByLabel: "authz-poc"}
		clusterRole.Rules = catalog.Rules[role]
		return nil
	})
	return err
}

func (b *RBAC) bind(ctx context.Context, binding *rbacv1.ClusterRoleBinding, role, user string) error {
	_, err := controllerutil.CreateOrUpdate(ctx, b.Client, binding, func() error {
		binding.Labels = map[string]string{ManagedByLabel: "authz-poc"}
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
		role.Labels = map[string]string{ManagedByLabel: "authz-poc"}
		role.Rules = []rbacv1.PolicyRule{
			{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
			{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, ResourceNames: []string{account}, Verbs: accountVerbs[g.Spec.RoleRef]}}
		return nil
	}); err != nil {
		return err
	}
	return b.bind(ctx, binding, role.Name, g.Spec.Subject.Name)
}
