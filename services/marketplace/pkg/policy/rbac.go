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

// Package policy turns the Policies of the marketplace into the RBAC that lets workspaces
// bind the APIExports of providers.
package policy

import (
	"strings"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/kcp-dev/logicalcluster/v3"
)

const (
	// Every object the marketplace writes into a provider workspace carries this label.
	managedByLabel = "app.kubernetes.io/managed-by"
	managedBy      = "marketplace"

	policyClusterAnnotation = "marketplace.platform-mesh.io/policy-cluster"
	policyAnnotation        = "marketplace.platform-mesh.io/policy"
	exportAnnotation        = "marketplace.platform-mesh.io/export"

	readyCondition = "Ready"
)

// Policy reasons.
const (
	appliedReason      = "Applied"
	noWorkspacesReason = "NoWorkspaces"
	applyFailedReason  = "ApplyFailed"
)

const (
	// clusterGroupPrefix is the group prefix kcp puts on a requester with scoped identity.
	clusterGroupPrefix = "system:cluster:"
	// bindingClusterGroupPrefix is the group prefix used by kcp to signify the
	// workspace the APIBinding is created in.
	bindingClusterGroupPrefix = "system:kcp:apibinding:cluster:"

	apisGroup          = "apis.kcp.io"
	apiExportsResource = "apiexports"
	clusterRoleKind    = "ClusterRole"
)

// Workspace is a workspace that takes part in the marketplace.
type Workspace struct {
	// Cluster is the logical cluster ID of the workspace.
	Cluster string
	Path    string
}

// Objects are the ClusterRoles and ClusterRoleBindings of one provider workspace.
type Objects struct {
	ClusterRoles        []rbacv1.ClusterRole
	ClusterRoleBindings []rbacv1.ClusterRoleBinding
}

// RBAC is what the policies allow, as the objects each provider workspace should hold, by
// the logical cluster ID of that workspace. Per policy and export it is one ClusterRole and
// one ClusterRoleBinding of the same name.
func RBAC(policies []pmmarketplacev1alpha1.Policy, workspaces []Workspace) map[string]Objects {
	rbac := map[string]Objects{}
	for _, policy := range policies {
		subjects := groups(policy, workspaces)
		if len(subjects) == 0 {
			continue
		}
		seen := sets.New[pmmarketplacev1alpha1.ExportReference]()
		for _, rule := range policy.Spec.Rules {
			for _, export := range rule.Exports {
				if seen.Has(export) {
					continue
				}
				seen.Insert(export)
				objects := rbac[export.Cluster]
				objects.ClusterRoles = append(objects.ClusterRoles, rbacv1.ClusterRole{
					ObjectMeta: objectMeta(policy, export),
					Rules: []rbacv1.PolicyRule{{
						APIGroups:     []string{apisGroup},
						Resources:     []string{apiExportsResource},
						ResourceNames: []string{export.Name},
						Verbs:         []string{string(pmmarketplacev1alpha1.Bind)},
					}},
				})
				objects.ClusterRoleBindings = append(objects.ClusterRoleBindings, rbacv1.ClusterRoleBinding{
					ObjectMeta: objectMeta(policy, export),
					Subjects:   subjects,
					RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: clusterRoleKind, Name: name(policy, export)},
				})
				rbac[export.Cluster] = objects
			}
		}
	}
	return rbac
}

// groups are the groups of the workspaces the subjects of policy name. A subject counts only
// when it lies in the workspace that holds the policy, so a policy never reaches outside it.
func groups(policy pmmarketplacev1alpha1.Policy, workspaces []Workspace) []rbacv1.Subject {
	own := pathOf(logicalcluster.From(&policy), workspaces)
	if own.Empty() {
		return nil
	}
	clusters := sets.New[string]()
	for _, subject := range policy.Spec.Subjects {
		path, descendants := strings.CutSuffix(subject.Path, ":*")
		top := logicalcluster.NewPath(path)
		if !top.HasPrefix(own) {
			continue
		}
		for _, workspace := range workspaces {
			at := logicalcluster.NewPath(workspace.Path)
			if at == top || descendants && at.HasPrefix(top) {
				clusters.Insert(workspace.Cluster)
			}
		}
	}
	var result []rbacv1.Subject
	for _, cluster := range sets.List(clusters) {
		for _, prefix := range []string{clusterGroupPrefix, bindingClusterGroupPrefix} {
			result = append(result, rbacv1.Subject{
				APIGroup: rbacv1.GroupName,
				Kind:     rbacv1.GroupKind,
				Name:     prefix + cluster,
			})
		}
	}
	return result
}

func pathOf(cluster logicalcluster.Name, workspaces []Workspace) logicalcluster.Path {
	for _, workspace := range workspaces {
		if workspace.Cluster == cluster.String() {
			return logicalcluster.NewPath(workspace.Path)
		}
	}
	return logicalcluster.Path{}
}

func name(policy pmmarketplacev1alpha1.Policy, export pmmarketplacev1alpha1.ExportReference) string {
	return "marketplace:" + logicalcluster.From(&policy).String() + ":" + policy.Name + ":" + export.Name
}

func objectMeta(policy pmmarketplacev1alpha1.Policy, export pmmarketplacev1alpha1.ExportReference) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:   name(policy, export),
		Labels: map[string]string{managedByLabel: managedBy},
		Annotations: map[string]string{
			policyClusterAnnotation: logicalcluster.From(&policy).String(),
			policyAnnotation:        policy.Name,
			exportAnnotation:        export.Name,
		},
	}
}
