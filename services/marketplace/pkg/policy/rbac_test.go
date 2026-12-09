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

package policy_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/marketplace/pkg/policy"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRBAC(t *testing.T) {
	t.Run("PolicyWithOneExport_SingleOrgAsSubject", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme:*"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		workspaces := []policy.Workspace{{Cluster: "org1", Path: "root:orgs:acme"}}
		meta := metav1.ObjectMeta{
			Name:   "marketplace:org1:engineering:offer",
			Labels: map[string]string{"app.kubernetes.io/managed-by": "marketplace"},
			Annotations: map[string]string{
				"marketplace.platform-mesh.io/policy-cluster": "org1",
				"marketplace.platform-mesh.io/policy":         "engineering",
				"marketplace.platform-mesh.io/export":         "offer",
			},
		}
		expected := map[string]policy.Objects{
			"provider1": {
				ClusterRoles: []rbacv1.ClusterRole{{
					ObjectMeta: meta,
					Rules: []rbacv1.PolicyRule{{
						APIGroups:     []string{"apis.kcp.io"},
						Resources:     []string{"apiexports"},
						ResourceNames: []string{"offer"},
						Verbs:         []string{"bind"},
					}},
				}},
				ClusterRoleBindings: []rbacv1.ClusterRoleBinding{{
					ObjectMeta: meta,
					Subjects: []rbacv1.Subject{{
						APIGroup: "rbac.authorization.k8s.io",
						Kind:     "Group",
						Name:     "system:cluster:org1",
					}},
					RoleRef: rbacv1.RoleRef{
						APIGroup: "rbac.authorization.k8s.io",
						Kind:     "ClusterRole",
						Name:     "marketplace:org1:engineering:offer",
					},
				}},
			},
		}

		rbac := policy.RBAC(policies, workspaces)

		require.Equal(t, expected, rbac, "provider1 must get one ClusterRole for the bind and one ClusterRoleBinding naming the org workspace")
	})

	workspaces := []policy.Workspace{
		{Cluster: "org1", Path: "root:orgs:acme"},
		{Cluster: "team1", Path: "root:orgs:acme:team-a"},
		{Cluster: "project1", Path: "root:orgs:acme:team-a:project"},
		{Cluster: "team2", Path: "root:orgs:acme:team-b"},
		{Cluster: "org2", Path: "root:orgs:acme-two"},
		{Cluster: "org3", Path: "root:orgs:other"},
	}
	subjectCases := []struct {
		name          string
		policyCluster string
		subject       string
		named         []string
	}{
		{
			name:          "SubjectIsOwnOrg_NamesOrgAndEveryWorkspaceBelow",
			policyCluster: "org1",
			subject:       "root:orgs:acme:*",
			named:         []string{"system:cluster:org1", "system:cluster:team1", "system:cluster:project1", "system:cluster:team2"},
		},
		{
			name:          "SubjectBelowOwnOrg_NamesOnlyThatWorkspaceAndBelow",
			policyCluster: "org1",
			subject:       "root:orgs:acme:team-a:*",
			named:         []string{"system:cluster:team1", "system:cluster:project1"},
		},
		{
			name:          "SubjectAboveOwnOrg_NoObjects",
			policyCluster: "org1",
			subject:       "root:orgs:*",
		},
		{
			name:          "SubjectIsAnotherOrg_NoObjects",
			policyCluster: "org1",
			subject:       "root:orgs:other:*",
		},
		{
			name:          "SubjectSharesOnlyAStringPrefixWithOwnOrg_NoObjects",
			policyCluster: "org1",
			subject:       "root:orgs:acme-two:*",
		},
		{
			name:          "OwnWorkspaceUnknown_NoObjects",
			policyCluster: "org9",
			subject:       "root:orgs:acme:*",
		},
		{
			name:          "SubjectMatchesNoWorkspace_NoObjects",
			policyCluster: "org1",
			subject:       "root:orgs:acme:team-x:*",
		},
		{
			name:          "SubjectWithoutWildcard_NamesOnlyThatWorkspace",
			policyCluster: "org1",
			subject:       "root:orgs:acme:team-a",
			named:         []string{"system:cluster:team1"},
		},
		{
			name:          "SubjectWithoutWildcardIsAnotherOrg_NoObjects",
			policyCluster: "org1",
			subject:       "root:orgs:other",
		},
	}
	for _, c := range subjectCases {
		t.Run(c.name, func(t *testing.T) {
			policies := []pmmarketplacev1alpha1.Policy{{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "engineering",
					Annotations: map[string]string{"kcp.io/cluster": c.policyCluster},
				},
				Spec: pmmarketplacev1alpha1.PolicySpec{
					Subjects: []pmmarketplacev1alpha1.Subject{{Path: c.subject}},
					Rules: []pmmarketplacev1alpha1.Rule{{
						Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
						Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
					}},
				},
			}}

			rbac := policy.RBAC(policies, workspaces)

			if c.named == nil {
				require.Empty(t, rbac, "subject %s of a policy in %s must give no ClusterRole and no ClusterRoleBinding", c.subject, c.policyCluster)
				return
			}
			require.Len(t, rbac["provider1"].ClusterRoleBindings, 1, "subject %s of a policy in %s must give one ClusterRoleBinding in provider1", c.subject, c.policyCluster)
			var named []string
			for _, subject := range rbac["provider1"].ClusterRoleBindings[0].Subjects {
				named = append(named, subject.Name)
			}
			require.ElementsMatch(t, c.named, named, "groups named for subject %s of a policy in %s", c.subject, c.policyCluster)
		})
	}

	t.Run("ExportInTwoRulesOfOnePolicy_OneClusterRoleAndOneClusterRoleBinding", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{
					{
						Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
						Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
					},
					{
						Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
						Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
					},
				},
			},
		}}

		rbac := policy.RBAC(policies, workspaces)

		require.Len(t, rbac["provider1"].ClusterRoles, 1, "an export named in two rules of one policy must give one ClusterRole")
		require.Len(t, rbac["provider1"].ClusterRoleBindings, 1, "an export named in two rules of one policy must give one ClusterRoleBinding")
	})

	t.Run("ExportOfSameNameInTwoProviders_OneClusterRoleAndOneClusterRoleBindingInEach", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider2", Name: "offer"},
					},
				}},
			},
		}}

		rbac := policy.RBAC(policies, workspaces)

		for _, provider := range []string{"provider1", "provider2"} {
			require.Len(t, rbac[provider].ClusterRoles, 1, "%s holds an export the policy names and must get one ClusterRole", provider)
			require.Len(t, rbac[provider].ClusterRoleBindings, 1, "%s holds an export the policy names and must get one ClusterRoleBinding", provider)
		}
	})

	t.Run("TwoSubjectsCoverSameWorkspace_NamesItOnce", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{
					{Path: "root:orgs:acme:team-a:*"},
					{Path: "root:orgs:acme:team-a"},
				},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}

		rbac := policy.RBAC(policies, workspaces)

		named := map[string][]string{}
		for _, binding := range rbac["provider1"].ClusterRoleBindings {
			for _, subject := range binding.Subjects {
				named[binding.Name] = append(named[binding.Name], subject.Name)
			}
		}
		expected := map[string][]string{
			"marketplace:org1:engineering:offer": {"system:cluster:project1", "system:cluster:team1"},
		}
		require.Equal(t, expected, named, "team-a is covered by both subjects and must be named once")
	})

	t.Run("TwoPoliciesForSameExport_TwoClusterRoleBindings", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "engineering",
					Annotations: map[string]string{"kcp.io/cluster": "org1"},
				},
				Spec: pmmarketplacev1alpha1.PolicySpec{
					Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme:team-a"}},
					Rules: []pmmarketplacev1alpha1.Rule{{
						Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
						Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
					}},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "sales",
					Annotations: map[string]string{"kcp.io/cluster": "org1"},
				},
				Spec: pmmarketplacev1alpha1.PolicySpec{
					Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme:team-b"}},
					Rules: []pmmarketplacev1alpha1.Rule{{
						Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
						Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
					}},
				},
			},
		}

		rbac := policy.RBAC(policies, workspaces)

		named := map[string][]string{}
		for _, binding := range rbac["provider1"].ClusterRoleBindings {
			for _, subject := range binding.Subjects {
				named[binding.Name] = append(named[binding.Name], subject.Name)
			}
		}
		expected := map[string][]string{
			"marketplace:org1:engineering:offer": {"system:cluster:team1"},
			"marketplace:org1:sales:offer":       {"system:cluster:team2"},
		}
		require.Equal(t, expected, named, "each policy must get its own ClusterRoleBinding for the export, naming only its own subjects")
	})

	t.Run("SubjectNamesSeveralWorkspaces_GroupsAreSorted", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme:*"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}

		rbac := policy.RBAC(policies, workspaces)

		named := map[string][]string{}
		for _, binding := range rbac["provider1"].ClusterRoleBindings {
			for _, subject := range binding.Subjects {
				named[binding.Name] = append(named[binding.Name], subject.Name)
			}
		}
		expected := map[string][]string{
			"marketplace:org1:engineering:offer": {"system:cluster:org1", "system:cluster:project1", "system:cluster:team1", "system:cluster:team2"},
		}
		require.Equal(t, expected, named, "groups must come sorted by name, whatever the order of the workspaces")
	})
}
