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

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// inheritedOwnersBinding binds the owners of an account's ancestors to its owner role.
const inheritedOwnersBinding = "platform-mesh:inherited-owners"

// maxDepth bounds the walk up the account tree against a cycle in AccountInfo.
const maxDepth = 64

func descendantClusters(ctx context.Context, accounts Lister, cluster string) ([]string, error) {
	var infos pmcorev1alpha1.AccountInfoList
	if err := accounts.List(ctx, &infos); err != nil {
		return nil, err
	}
	children := map[string][]string{}
	for i := range infos.Items {
		info := &infos.Items[i]
		if parent := info.Spec.ParentAccount; parent != nil && info.Spec.Account.GeneratedClusterId != "" {
			children[parent.GeneratedClusterId] = append(children[parent.GeneratedClusterId], info.Spec.Account.GeneratedClusterId)
		}
	}
	queue := []string{cluster}
	seen := map[string]bool{cluster: true}
	for i := 0; i < len(queue); i++ {
		for _, child := range children[queue[i]] {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	return queue[1:], nil
}

func (r *AccountReconciler) syncInherited(ctx context.Context, ws ctrlruntimeclient.Client, info *pmcorev1alpha1.AccountInfo) error {
	subjects, err := r.inheritedOwners(ctx, info)
	if err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: inheritedOwnersBinding}}
	if len(subjects) == 0 {
		return ctrlruntimeclient.IgnoreNotFound(ws.Delete(ctx, binding))
	}
	return ensureRBACObject(ctx, ws, binding, func() error {
		binding.Labels = managedLabels()
		binding.Labels[pmauthorization.InheritedLabel] = "true"
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: pmauthorization.RoleName(owner)}
		binding.Subjects = subjects
		return nil
	})
}

func (r *AccountReconciler) inheritedOwners(ctx context.Context, info *pmcorev1alpha1.AccountInfo) ([]rbacv1.Subject, error) {
	var owners []rbacv1.Subject
	for range maxDepth {
		parent := info.Spec.ParentAccount
		if parent == nil || parent.GeneratedClusterId == "" {
			return uniqueSubjects(owners), nil
		}
		parentClient, err := r.Workspaces.Authorization(parent.GeneratedClusterId)
		if err != nil {
			return nil, err
		}
		assignments, err := listAssignments(ctx, parentClient)
		if err != nil {
			return nil, err
		}
		owners = append(owners, rbacSubjects(assignments, owner)...)
		core, err := r.Workspaces.Core(parent.GeneratedClusterId)
		if err != nil {
			return nil, err
		}
		info = &pmcorev1alpha1.AccountInfo{}
		if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, info); err != nil {
			if apierrors.IsNotFound(err) {
				return uniqueSubjects(owners), nil
			}
			return nil, err
		}
	}
	return nil, fmt.Errorf("account tree deeper than %d", maxDepth)
}
