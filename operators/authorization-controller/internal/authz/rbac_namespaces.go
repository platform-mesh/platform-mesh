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

	pmauthorization "go.platform-mesh.io/apis/authorization"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const namespaceAccessRole = "platform-mesh:namespace:workspace-access"

// Namespace roles use RoleBindings, so their rules apply only inside a single
// namespace. Workspace entry, discovery and self-reviews need a ClusterRoleBinding.
var namespaceAccessRules = []rbacv1.PolicyRule{
	{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
	{NonResourceURLs: []string{"/api", "/api/*", "/apis", "/apis/*", "/openapi/*", "/version"}, Verbs: []string{"get"}},
	{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"selfsubjectaccessreviews"}, Verbs: []string{"create"}},
}

// namespaceContents are the core resources of a namespace.
var namespaceContents = []string{"configmaps", "secrets", "events", "serviceaccounts", "resourcequotas", "limitranges"}

// The model's defaults for generated types: creating needs owner, everything
// else member.
var (
	memberVerbs = []string{"get", "list", "watch", "update", "patch", "delete"}
	ownerVerbs  = []string{"create"}
)

func namespaceCoreRules() map[string][]rbacv1.PolicyRule {
	memberRules := []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: namespaceContents, Verbs: memberVerbs},
		{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"rolebindings"}, Verbs: []string{"get_iam_roles", "get_iam_users"}},
	}
	ownerRules := append(slices.Clone(memberRules),
		rbacv1.PolicyRule{APIGroups: []string{""}, Resources: namespaceContents, Verbs: ownerVerbs},
		rbacv1.PolicyRule{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"rolebindings"}, Verbs: []string{"manage_iam_roles"}},
	)
	return map[string][]rbacv1.PolicyRule{member: memberRules, owner: ownerRules}
}

func (b *rbac) ensureNamespaceRoles(ctx context.Context, rules map[string][]rbacv1.PolicyRule) error {
	for _, role := range []string{owner, member} {
		if err := b.ensureNamespaceRole(ctx, pmauthorization.NamespaceRoleName(role), rules[role]); err != nil {
			return err
		}
	}

	return nil
}

func (b *rbac) syncNamespaceWorkspaceAccess(ctx context.Context, bindings []rbacv1.RoleBinding, onlyUsers bool) error {
	var subjects []rbacv1.Subject
	for i := range bindings {
		binding := &bindings[i]
		if _, ok := pmauthorization.NamespaceRoleOf(binding); !ok || !binding.DeletionTimestamp.IsZero() {
			continue
		}
		for _, subject := range binding.Subjects {
			switch subject.Kind {
			case rbacv1.UserKind:
				if _, err := pmauthorization.OpenFGAUser(subject.Name); !onlyUsers || err == nil {
					subjects = append(subjects, subject)
				}
			case rbacv1.GroupKind:
				if !onlyUsers {
					subjects = append(subjects, subject)
				}
			}
		}
	}
	access := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: namespaceAccessRole}}
	if len(subjects) == 0 {
		return ctrlruntimeclient.IgnoreNotFound(b.client.Delete(ctx, access))
	}
	if err := b.ensureNamespaceRole(ctx, namespaceAccessRole, namespaceAccessRules); err != nil {
		return err
	}
	return ensureRBACObject(ctx, b.client, access, func() error {
		access.Labels = managedLabels()
		access.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: namespaceAccessRole}
		access.Subjects = uniqueSubjects(subjects)
		return nil
	})
}

func (b *rbac) ensureNamespaceRole(ctx context.Context, name string, rules []rbacv1.PolicyRule) error {
	clusterRole := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}}
	return ensureRBACObject(ctx, b.client, clusterRole, func() error {
		clusterRole.Labels = managedLabels()
		clusterRole.Rules = rules
		return nil
	})
}
