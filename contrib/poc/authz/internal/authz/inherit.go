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
	"slices"
	"sort"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// InheritedOwnersBinding binds, in an account workspace, the owners of every
// ancestor account to the owner role. It is the RBAC counterpart of OpenFGA's
// "owner from parent": native RBAC has no hierarchy, so the inheritance is
// materialized, workspace by workspace.
const InheritedOwnersBinding = "platform-mesh:authz-poc:inherited-owners"

// maxDepth bounds the walk up the account tree against a cycle in AccountInfo.
const maxDepth = 64

// SyncInheritance materializes inherited owners in the account workspace
// cluster and in all of its descendants: an owner assignment in an account changes
// what every account below it inherits.
func (r *Reconciler) SyncInheritance(ctx context.Context, cluster string) error {
	queue := []string{cluster}
	seen := map[string]bool{}
	var errs []error
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		if err := r.syncInherited(ctx, next); err != nil {
			errs = append(errs, fmt.Errorf("inherited owners of %s: %w", next, err))
			continue
		}
		children, err := r.childClusters(ctx, next)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		queue = append(queue, children...)
	}
	return errors.Join(errs...)
}

func (r *Reconciler) syncInherited(ctx context.Context, cluster string) error {
	owners, err := r.inheritedOwners(ctx, cluster)
	if err != nil {
		return err
	}
	ws, err := r.Workspaces.Authorization(cluster)
	if err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: InheritedOwnersBinding}}
	if len(owners) == 0 {
		if err := ws.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return nil
	}
	catalog, err := BuildCatalog(ctx, r.Workspaces, cluster)
	if err != nil {
		return err
	}
	if err := (&RBAC{Client: ws}).EnsureRole(ctx, owner, catalog); err != nil {
		return err
	}
	_, err = controllerutil.CreateOrUpdate(ctx, ws, binding, func() error {
		binding.Labels = managedLabels()
		binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: RoleName(owner)}
		binding.Subjects = nil
		for _, name := range owners {
			binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: "User", APIGroup: rbacv1.GroupName, Name: name})
		}
		return nil
	})
	return err
}

// inheritedOwners returns the subjects of the active owner assignments of all
// ancestor accounts, sorted. An organization has no ancestor account.
func (r *Reconciler) inheritedOwners(ctx context.Context, cluster string) ([]string, error) {
	var owners []string
	current := cluster
	for range maxDepth {
		core, err := r.Workspaces.Core(current)
		if err != nil {
			return nil, err
		}
		var info pmcorev1alpha1.AccountInfo
		if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
			if apierrors.IsNotFound(err) {
				// Not an account workspace (any more): nothing is inherited.
				return nil, nil
			}
			return nil, err
		}
		parent := info.Spec.ParentAccount
		if parent == nil || parent.GeneratedClusterId == "" {
			slices.Sort(owners)
			return slices.Compact(owners), nil
		}
		parentClient, err := r.Workspaces.Authorization(parent.GeneratedClusterId)
		if err != nil {
			return nil, err
		}
		var assignments pmauthorizationv1alpha1.RoleAssignmentList
		if err := parentClient.List(ctx, &assignments); err != nil {
			return nil, err
		}
		for i := range assignments.Items {
			assignment := &assignments.Items[i]
			if assignment.DeletionTimestamp.IsZero() && slices.Contains(assignment.Finalizers, pmauthorizationv1alpha1.RoleAssignmentFinalizer) && assignment.Spec.RoleRef == owner && validateRoleAssignment(assignment) == nil {
				owners = append(owners, assignment.Spec.Subject.Name)
			}
		}
		current = parent.GeneratedClusterId
	}
	return nil, fmt.Errorf("account tree deeper than %d", maxDepth)
}

// childClusters returns the logical clusters of the accounts whose parent is
// the account in cluster, from the AccountInfo cache. An account created after
// the listing gets its inherited owners from its own AccountInfo event.
func (r *Reconciler) childClusters(ctx context.Context, cluster string) ([]string, error) {
	if r.Accounts == nil {
		return nil, fmt.Errorf("account listing is not configured")
	}
	var infos pmcorev1alpha1.AccountInfoList
	if err := r.Accounts.List(ctx, &infos); err != nil {
		return nil, fmt.Errorf("listing accounts: %w", err)
	}
	var clusters []string
	for i := range infos.Items {
		info := &infos.Items[i]
		parent := info.Spec.ParentAccount
		if parent != nil && parent.GeneratedClusterId == cluster && info.Spec.Account.GeneratedClusterId != "" && info.Spec.Account.GeneratedClusterId != cluster {
			clusters = append(clusters, info.Spec.Account.GeneratedClusterId)
		}
	}
	sort.Strings(clusters)
	return slices.Compact(clusters), nil
}
