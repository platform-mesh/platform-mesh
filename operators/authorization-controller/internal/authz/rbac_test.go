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
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func allows(rules []rbacv1.PolicyRule, group, resource, verb string) bool {
	for _, rule := range rules {
		if slices.Contains(rule.APIGroups, group) && slices.Contains(rule.Resources, resource) && slices.Contains(rule.Verbs, verb) {
			return true
		}
	}
	return false
}

func TestAccountRolesHaveBoundedBindRules(t *testing.T) {
	s := testScheme(t)
	ws := accountWorkspace(s, "org", "")
	r := AccountReconciler{Backend: pmauthorization.BackendKube, Workspaces: allFrom(reach(map[string]ctrlruntimeclient.Client{"org": ws}))}
	require.NoError(t, r.reconcileWorkspace(t.Context(), "org"))
	for _, role := range []string{owner, member} {
		t.Run(role, func(t *testing.T) {
			var clusterRole rbacv1.ClusterRole
			require.NoError(t, ws.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: pmauthorization.RoleName(role)}, &clusterRole))
			require.Equal(t, "true", clusterRole.Labels[pmauthorization.ManagedLabel])
			for _, verb := range []string{"get", "list", "watch", "create", "update", "patch", "delete"} {
				read := slices.Contains([]string{"get", "list", "watch"}, verb)
				require.Equal(t, read || role == owner, allows(clusterRole.Rules, rbacv1.GroupName, "clusterrolebindings", verb), verb)
			}
			var bindRules []rbacv1.PolicyRule
			for _, rule := range clusterRole.Rules {
				if slices.Contains(rule.Verbs, "bind") {
					bindRules = append(bindRules, rule)
				}
			}
			if role == owner {
				require.Equal(t, []rbacv1.PolicyRule{{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles"}, ResourceNames: []string{pmauthorization.RoleName(owner), pmauthorization.RoleName(member)}, Verbs: []string{"bind"}}}, bindRules)
			} else {
				require.Empty(t, bindRules)
			}
		})
	}
}

func TestReconcileParentAccountPermissions(t *testing.T) {
	for _, role := range []string{owner, member} {
		t.Run(role, func(t *testing.T) {
			ctx := t.Context()
			s := testScheme(t)
			account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "child", UID: "account-uid"}}
			binding := pmauthorization.NewBinding("local", role, "alice")
			team := rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "team"}
			binding.Subjects = append(binding.Subjects, team, rbacv1.Subject{Kind: rbacv1.ServiceAccountKind, Name: "skipped", Namespace: "default"})
			parent := accountWorkspace(s, "org", "", account)
			child := accountWorkspace(s, "child", "org", binding)
			r := AccountReconciler{Backend: pmauthorization.BackendKube, Workspaces: allFrom(reach(map[string]ctrlruntimeclient.Client{"org": parent, "child": child}))}
			require.NoError(t, r.reconcileWorkspace(ctx, "child"))
			name := "platform-mesh:account:child:" + role
			var parentBinding rbacv1.ClusterRoleBinding
			var rules rbacv1.ClusterRole
			key := ctrlruntimeclient.ObjectKey{Name: name}
			require.NoError(t, parent.Get(ctx, key, &parentBinding))
			require.NoError(t, parent.Get(ctx, key, &rules))
			require.Equal(t, name, parentBinding.RoleRef.Name)
			require.ElementsMatch(t, []rbacv1.Subject{binding.Subjects[0], team}, parentBinding.Subjects)
			ref := metav1.OwnerReference{APIVersion: pmcorev1alpha1.SchemeGroupVersion.String(), Kind: "Account", Name: account.Name, UID: account.UID}
			require.Equal(t, []metav1.OwnerReference{ref}, parentBinding.OwnerReferences)
			require.Equal(t, []metav1.OwnerReference{ref}, rules.OwnerReferences)
			require.Equal(t, []string{account.Name}, rules.Rules[1].ResourceNames)
			require.Equal(t, role == owner, allows(rules.Rules, pmcorev1alpha1.GroupName, "accounts", "delete"))
			require.NoError(t, child.Delete(ctx, binding))
			require.NoError(t, r.reconcileWorkspace(ctx, "child"))
			require.True(t, apierrors.IsNotFound(parent.Get(ctx, key, &parentBinding)))
			require.True(t, apierrors.IsNotFound(parent.Get(ctx, key, &rules)))
		})
	}
}

func TestNamespaceRolesGrantOnlyNamespacedRulesAndWorkspaceEntry(t *testing.T) {
	s := testScheme(t)
	assignment := pmauthorization.NewNamespaceBinding("team", "grant", member, "alice")
	ws := accountWorkspace(s, "org", "", assignment)
	r := AccountReconciler{
		Backend:    pmauthorization.BackendKube,
		Workspaces: allFrom(reach(map[string]ctrlruntimeclient.Client{"org": ws})),
	}
	require.NoError(t, r.reconcileWorkspace(t.Context(), "org"))
	for _, role := range []string{owner, member} {
		var namespaceRole rbacv1.ClusterRole
		require.NoError(t, ws.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: pmauthorization.NamespaceRoleName(role)}, &namespaceRole))
		require.True(t, allows(namespaceRole.Rules, "", "configmaps", "get"))
		require.Equal(t, role == owner, allows(namespaceRole.Rules, "", "configmaps", "create"))
		require.Equal(t, role == owner, allows(namespaceRole.Rules, rbacv1.GroupName, "rolebindings", "manage_iam_roles"))
		require.False(t, allows(namespaceRole.Rules, rbacv1.GroupName, "clusterrolebindings", "create"))
		for _, rule := range namespaceRole.Rules {
			require.Empty(t, rule.NonResourceURLs)
		}
	}
	var access rbacv1.ClusterRoleBinding
	key := ctrlruntimeclient.ObjectKey{Name: namespaceAccessRole}
	require.NoError(t, ws.Get(t.Context(), key, &access))
	require.Equal(t, assignment.Subjects, access.Subjects)
	require.Equal(t, namespaceAccessRole, access.RoleRef.Name)
	var role rbacv1.ClusterRole
	require.NoError(t, ws.Get(t.Context(), key, &role))
	require.Equal(t, namespaceAccessRules, role.Rules)

	require.NoError(t, ws.Delete(t.Context(), assignment))
	require.NoError(t, r.reconcileWorkspace(t.Context(), "org"))
	require.True(t, apierrors.IsNotFound(ws.Get(t.Context(), key, &access)))
}
