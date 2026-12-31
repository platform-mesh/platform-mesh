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
	"slices"
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/platform-mesh/tests/framework/iam"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// The roles scenario: the owner of an organization has made a colleague a
// member of an account, on the members page of the portal, that is through
// the IAM service. Another colleague was invited and got no role. After the
// upgrade the member still gets into the account and the guest still does
// not, each logged in as themselves.
//
// The shared account member can create a child there. Its
// creator lost the owner role before upgrade. The release makes them owner
// again when it reconciles the account, the upgrade must not keep that.
const (
	rolesOrg     = "upgrade-iam"
	rolesOwner   = "owner@upgrade-iam.example.com"
	rolesMember  = "member@upgrade-iam.example.com"
	rolesGuest   = "guest@upgrade-iam.example.com"
	rolesScoped  = rolesAccount + ":scoped"
	rolesAccount = "shared"
)

// Roles is the roles scenario.
func Roles() Scenario {
	var (
		org     = tenant.OrganizationPath(rolesOrg)
		scoped  = tenant.AccountPath(rolesOrg, rolesScoped)
		account = tenant.AccountPath(rolesOrg, rolesAccount)
	)
	identity := []identity{
		accountIdentity(tenant.OrgsPath, rolesOrg),
		organizationIdentity(rolesOrg),
		accountIdentity(org, rolesAccount),
	}

	return Scenario{
		Name: "roles",

		// ORDER MATTERS. Every step builds on the ones before it.
		Seed: []Step{
			// 1. The organization, and its owner able to log in: the
			//    owner is who grants the role in step 5.
			{Name: "organization", Run: seedOrganization(rolesOrg, rolesOwner)},
			{Name: "password of the owner", Run: seedPassword(rolesOrg, rolesOwner)},
			// 2. The two colleagues. An invite makes its user a user of
			//    the realm, so the password comes after the invite.
			{Name: "invite of the member", Run: seedInvite(rolesOrg, "member", rolesMember)},
			{Name: "password of the member", Run: seedPassword(rolesOrg, rolesMember)},
			{Name: "invite of the guest", Run: seedInvite(rolesOrg, "guest", rolesGuest)},
			{Name: "password of the guest", Run: seedPassword(rolesOrg, rolesGuest)},
			// 3. The account the role is on, with data to read in it.
			{Name: "account", Run: seedAccount(org, rolesAccount, rolesOwner)},
			{Name: "data in the account", Run: seedData(account)},
			// 4. After the account and both users: the role.
			{Name: "member role", Run: grantRole(rolesOrg, rolesAccount, rolesOwner, rolesMember, iam.RoleMember)},
			{Name: "scoped account", Run: seedAccount(account, "scoped", rolesMember)},
			{Name: "scoped data", Run: seedData(scoped)},
			{Name: "creator initially reads", Run: validateReads(rolesOrg, rolesMember, scoped)},
			{Name: "namespace membership", Run: func(ctx context.Context, env Environment) error {
				token, err := login(ctx, env, rolesOrg, rolesOwner)
				if err != nil {
					return err
				}
				return iam.GrantNamespace(ctx, env, rolesOrg, rolesScoped, metav1.NamespaceDefault, token, rolesGuest, iam.RoleMember)
			}},
			{Name: "identities", Run: seedIdentity(rolesOrg, identity...)},
			{Name: "remove creator", Run: revokeRole(rolesOrg, rolesScoped, rolesOwner, rolesMember, iam.RoleOwner)},
			{Name: "creator loses access", Run: eventuallyDoesNotRead(rolesOrg, rolesMember, scoped)},
			// Last: the release does this whenever it reconciles the
			// account. Provoked here, or it depends on the time the
			// upgrade takes whether it happens before it.
			{Name: "reconcile of the scoped account", Run: touchLogicalCluster(scoped)},
			{Name: "release makes the creator owner again", Run: validateReads(rolesOrg, rolesMember, scoped)},
		},

		Validate: []Step{
			{Name: "organization", Run: validateOrganization(rolesOrg, rolesOwner)},
			{Name: "account", Run: validateAccount(org, rolesAccount)},
			{Name: "data in the account", Run: validateData(account)},
			{Name: "identities", Run: validateIdentity(rolesOrg, identity...)},
			// What the IAM service reports, and then what kcp enforces:
			// including permissions inherited through the namespace.
			{Name: "namespace member reads", Run: validateReads(rolesOrg, rolesGuest, scoped)},
			{Name: "roles of the account", Run: validateRoles(rolesOrg, rolesAccount, rolesOwner, map[string][]string{
				rolesOwner:  {iam.RoleOwner},
				rolesMember: {iam.RoleMember},
			})},
			{Name: "member reads the account", Run: validateReads(rolesOrg, rolesMember, account)},
			{Name: "member does not write", Run: validateDoesNotWrite(rolesOrg, rolesMember, account)},
			{Name: "guest is kept out", Run: validateDoesNotRead(rolesOrg, rolesGuest, account)},
		},

		// ORDER MATTERS. Each step checks or undoes the one before it.
		After: []Step{
			// Not in Validate: on the release the creator is owner again.
			{Name: "former creator is kept out", Run: validateDoesNotRead(rolesOrg, rolesMember, scoped)},
			{Name: "reconcile of the scoped account", Run: touchLogicalCluster(scoped)},
			{Name: "former creator stays out", Run: validateDoesNotRead(rolesOrg, rolesMember, scoped)},
			{Name: "migrated account assignment", Run: checkMemberBinding(account, "", rolesMember)},
			{Name: "migrated namespace assignment", Run: checkMemberBinding(scoped, metav1.NamespaceDefault, rolesGuest)},
			{Name: "take the role from the member", Run: revokeRole(rolesOrg, rolesAccount, rolesOwner, rolesMember, iam.RoleMember)},
			{Name: "member is kept out", Run: eventuallyDoesNotRead(rolesOrg, rolesMember, account)},
			{Name: "give the role to the guest", Run: grantRole(rolesOrg, rolesAccount, rolesOwner, rolesGuest, iam.RoleMember)},
			{Name: "guest reads the account", Run: validateReads(rolesOrg, rolesGuest, account)},
			{Name: "roles of the account", Run: validateRoles(rolesOrg, rolesAccount, rolesOwner, map[string][]string{
				rolesOwner: {iam.RoleOwner},
				rolesGuest: {iam.RoleMember},
			})},
			// 2. And back, so that Validate holds again on a kept
			//    cluster.
			{Name: "take the role from the guest", Run: revokeRole(rolesOrg, rolesAccount, rolesOwner, rolesGuest, iam.RoleMember)},
			{Name: "guest is kept out", Run: eventuallyDoesNotRead(rolesOrg, rolesGuest, account)},
			{Name: "give the role back to the member", Run: grantRole(rolesOrg, rolesAccount, rolesOwner, rolesMember, iam.RoleMember)},
			{Name: "member reads the account", Run: validateReads(rolesOrg, rolesMember, account)},
		},
	}
}

// readData reads the ConfigMap of seedData in the default namespace of the
// workspace at path, as the user, logged in to the organization.
func readData(ctx context.Context, env Environment, org, email, path string) error {
	cl, err := userClient(ctx, env, org, email, path)
	if err != nil {
		return err
	}
	return cl.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: metav1.NamespaceDefault, Name: dataName}, &corev1.ConfigMap{})
}

// validateReads: the user, logged in, reads the data in the workspace at
// path.
func validateReads(org, email, path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		if err := readData(ctx, env, org, email, path); err != nil {
			return fmt.Errorf("%s reading the data in %s: %w", email, path, err)
		}
		return nil
	}
}

// validateDoesNotRead: the user, logged in, is not allowed to read the data
// in the workspace at path.
func validateDoesNotRead(org, email, path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		return denied(readData(ctx, env, org, email, path), fmt.Sprintf("%s reading the data in %s", email, path))
	}
}

// eventuallyDoesNotRead is validateDoesNotRead for right after the user
// lost a role: it is called again until the change went through.
func eventuallyDoesNotRead(org, email, path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		return deniedSoon(readData(ctx, env, org, email, path), fmt.Sprintf("%s reading the data in %s", email, path))
	}
}

// validateDoesNotWrite: the user, logged in, is not allowed to create a
// ConfigMap in the workspace at path. Nothing is created: the request is a
// dry run, which is authorized like any other.
func validateDoesNotWrite(org, email, path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := userClient(ctx, env, org, email, path)
		if err != nil {
			return err
		}
		cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, Name: dataName + "-denied"}}
		return denied(cl.Create(ctx, cm, ctrlruntimeclient.DryRunAll), fmt.Sprintf("%s creating a configmap in %s", email, path))
	}
}

// touchLogicalCluster changes an annotation of the LogicalCluster at path, so
// that the controllers watching it reconcile it.
func touchLogicalCluster(path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		c, err := adminClient(ctx, env, path)
		if err != nil {
			return err
		}
		var cluster kcpcorev1alpha1.LogicalCluster
		if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, &cluster); err != nil {
			return err
		}
		before := cluster.DeepCopy()
		if cluster.Annotations == nil {
			cluster.Annotations = map[string]string{}
		}
		cluster.Annotations["upgrade-test.platform-mesh.io/touched"] = time.Now().Format(time.RFC3339Nano)
		return c.Patch(ctx, &cluster, ctrlruntimeclient.MergeFrom(before))
	}
}

func checkMemberBinding(path, namespace, user string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		c, err := adminClient(ctx, env, path)
		if err != nil {
			return err
		}
		key := ctrlruntimeclient.ObjectKey{Namespace: namespace, Name: pmauthorization.RoleAssignmentBindingName(iam.RoleMember, user)}
		var role string
		var subjects []rbacv1.Subject
		if namespace == "" {
			var binding rbacv1.ClusterRoleBinding
			if err := c.Get(ctx, key, &binding); err != nil {
				return err
			}
			role, _ = pmauthorization.RoleOf(&binding)
			subjects = binding.Subjects
		} else {
			var binding rbacv1.RoleBinding
			if err := c.Get(ctx, key, &binding); err != nil {
				return err
			}
			role, _ = pmauthorization.NamespaceRoleOf(&binding)
			subjects = binding.Subjects
		}
		if role != iam.RoleMember || !slices.Contains(subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}) {
			return fmt.Errorf("missing managed member assignment on %s in %s", key, path)
		}
		return nil
	}
}
