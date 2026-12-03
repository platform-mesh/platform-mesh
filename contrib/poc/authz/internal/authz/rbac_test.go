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
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func allows(rules []rbacv1.PolicyRule, group, resource, verb string) bool {
	for _, rule := range rules {
		if slices.Contains(rule.APIGroups, group) && slices.Contains(rule.Resources, resource) && slices.Contains(rule.Verbs, verb) {
			return true
		}
	}
	return false
}

func coreCatalog() Catalog { return Catalog{Rules: coreRules()} }

func TestRBACRoleAssignmentOwnershipAndRevocation(t *testing.T) {
	s := runtime.NewScheme()
	_ = rbacv1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).Build()
	b := RBAC{Client: c}
	ctx := context.Background()
	a := pmauthorizationv1alpha1.RoleAssignment{ObjectMeta: metav1.ObjectMeta{UID: types.UID("a")}, Spec: pmauthorizationv1alpha1.RoleAssignmentSpec{Subject: pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: "alice"}, RoleRef: pmauthorizationv1alpha1.RoleAssignmentRoleMember}}
	z := *a.DeepCopy()
	z.UID = "b"
	for _, g := range []*pmauthorizationv1alpha1.RoleAssignment{&a, &z} {
		require.NoError(t, b.ApplyRoleAssignment(ctx, g, coreCatalog()))
	}
	var role rbacv1.ClusterRole
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: RoleName("member")}, &role))
	require.Equal(t, coreRules()["member"], role.Rules)

	a.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	require.NoError(t, b.ApplyRoleAssignment(ctx, &a, Catalog{}))
	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, c.List(ctx, &bindings))
	require.Len(t, bindings.Items, 1, "surviving assignment lost")
	require.Equal(t, "alice", bindings.Items[0].Subjects[0].Name)
	require.Equal(t, RoleName("member"), bindings.Items[0].RoleRef.Name)
	z.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	require.NoError(t, b.ApplyRoleAssignment(ctx, &z, Catalog{}))
	require.NoError(t, c.List(ctx, &bindings))
	require.Empty(t, bindings.Items, "revocation left access")
}

func TestRBACRejectsUnknownAssignmentRoleBeforeWriting(t *testing.T) {
	s := runtime.NewScheme()
	_ = rbacv1.AddToScheme(s)
	c := fake.NewClientBuilder().WithScheme(s).Build()
	g := pmauthorizationv1alpha1.RoleAssignment{ObjectMeta: metav1.ObjectMeta{UID: "x"}, Spec: pmauthorizationv1alpha1.RoleAssignmentSpec{Subject: pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: "alice"}, RoleRef: "admin"}}
	require.Error(t, (&RBAC{Client: c}).ApplyRoleAssignment(context.Background(), &g, coreCatalog()))
	var list rbacv1.ClusterRoleBindingList
	_ = c.List(context.Background(), &list)
	require.Empty(t, list.Items, "partial projection")
}

func TestParentAccountProjection(t *testing.T) {
	for _, tc := range []struct {
		role  string
		verbs []string
	}{
		{member, []string{"get", "update", "patch"}},
		{owner, []string{"get", "update", "patch", "delete"}},
	} {
		t.Run(tc.role, func(t *testing.T) {
			ctx := t.Context()
			scheme := runtime.NewScheme()
			require.NoError(t, rbacv1.AddToScheme(scheme))
			parent := fake.NewClientBuilder().WithScheme(scheme).Build()
			backend := &RBAC{Client: parent}
			alice := newRoleAssignment("alice-assignment", "alice", tc.role)
			bob := newRoleAssignment("bob-assignment", "bob", tc.role)
			for _, a := range []*pmauthorizationv1alpha1.RoleAssignment{alice, bob} {
				require.NoError(t, backend.ApplyAccount(ctx, a, "payments"))
			}
			var roles rbacv1.ClusterRoleList
			require.NoError(t, parent.List(ctx, &roles))
			require.Len(t, roles.Items, 1)
			require.ElementsMatch(t, []rbacv1.PolicyRule{
				{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
				{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, ResourceNames: []string{"payments"}, Verbs: tc.verbs},
			}, roles.Items[0].Rules)
			now := metav1.Now()
			alice.DeletionTimestamp = &now
			require.NoError(t, backend.ApplyAccount(ctx, alice, ""))
			var bindings rbacv1.ClusterRoleBindingList
			require.NoError(t, parent.List(ctx, &bindings))
			require.Len(t, bindings.Items, 1)
			require.Equal(t, roles.Items[0].Name, bindings.Items[0].RoleRef.Name)
			require.Equal(t, []rbacv1.Subject{{Kind: "User", APIGroup: rbacv1.GroupName, Name: "bob"}}, bindings.Items[0].Subjects)
		})
	}
}
