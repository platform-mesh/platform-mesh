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

package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/sets"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kcp-dev/logicalcluster/v3"
	mcpcache "github.com/kcp-dev/multicluster-provider/pkg/cache"
)

// failure is something Apply could not write for a Policy.
type failure struct {
	// cluster is the logical cluster ID of the workspace that holds the Policy.
	cluster string
	name    string
	err     error
}

func (f *failure) Error() string { return f.err.Error() }

func (f *failure) Unwrap() error { return f.err }

// Apply makes the provider workspaces hold the ClusterRoles and ClusterRoleBindings of rbac,
// and deletes those the marketplace wrote earlier that rbac no longer has.
func Apply(
	ctx context.Context,
	lister mcpcache.Lister,
	clusterClient func(context.Context, string) (ctrlruntimeclient.Client, error),
	rbac map[string]Objects,
) error {
	// Only objects with the marketplace's label are listed, so nothing else is ever
	// updated or deleted.
	written := ctrlruntimeclient.MatchingLabels{managedByLabel: managedBy}
	var roles rbacv1.ClusterRoleList
	if err := lister.List(ctx, &roles, written); err != nil {
		return fmt.Errorf("listing the ClusterRoles in the provider workspaces: %w", err)
	}
	var bindings rbacv1.ClusterRoleBindingList
	if err := lister.List(ctx, &bindings, written); err != nil {
		return fmt.Errorf("listing the ClusterRoleBindings in the provider workspaces: %w", err)
	}
	existing := map[string]Objects{}
	for _, role := range roles.Items {
		cluster := logicalcluster.From(&role).String()
		objects := existing[cluster]
		objects.ClusterRoles = append(objects.ClusterRoles, role)
		existing[cluster] = objects
	}
	for _, binding := range bindings.Items {
		cluster := logicalcluster.From(&binding).String()
		objects := existing[cluster]
		objects.ClusterRoleBindings = append(objects.ClusterRoleBindings, binding)
		existing[cluster] = objects
	}

	// forPolicy ties err to the Policy named in annotations.
	forPolicy := func(annotations map[string]string, err error) error {
		return &failure{cluster: annotations[policyClusterAnnotation], name: annotations[policyAnnotation], err: err}
	}
	var errs []error
	clusters := sets.KeySet(rbac).Union(sets.KeySet(existing))
	for _, cluster := range sets.List(clusters) {
		objects := rbac[cluster]
		cl, err := clusterClient(ctx, cluster)
		if err != nil {
			if len(objects.ClusterRoles) == 0 {
				errs = append(errs, fmt.Errorf("getting a client for provider workspace %s: %w", cluster, err))
			}
			for _, role := range objects.ClusterRoles {
				errs = append(errs, forPolicy(role.Annotations, fmt.Errorf("getting a client for provider workspace %s to write ClusterRole %s: %w", cluster, role.Name, err)))
			}
			continue
		}
		failed := sets.New[string]()
		for _, role := range objects.ClusterRoles {
			i := slices.IndexFunc(existing[cluster].ClusterRoles, func(current rbacv1.ClusterRole) bool {
				return current.Name == role.Name
			})
			if i < 0 {
				if err := cl.Create(ctx, role.DeepCopy()); err != nil {
					errs = append(errs, forPolicy(role.Annotations, fmt.Errorf("creating ClusterRole %s in provider workspace %s: %w", role.Name, cluster, err)))
					failed.Insert(role.Name)
				}
				continue
			}
			current := existing[cluster].ClusterRoles[i]
			if equality.Semantic.DeepEqual(current.Rules, role.Rules) {
				continue
			}
			// kcp annotates the object and updates must include the annotation.
			updated := current.DeepCopy()
			updated.Rules = role.DeepCopy().Rules
			if err := cl.Update(ctx, updated); err != nil {
				errs = append(errs, forPolicy(role.Annotations, fmt.Errorf("updating ClusterRole %s in provider workspace %s: %w", role.Name, cluster, err)))
				failed.Insert(role.Name)
			}
		}
		for _, binding := range objects.ClusterRoleBindings {
			// A ClusterRoleBinding is not written while its ClusterRole is not what the
			// marketplace asked for.
			if failed.Has(binding.RoleRef.Name) {
				continue
			}
			i := slices.IndexFunc(existing[cluster].ClusterRoleBindings, func(current rbacv1.ClusterRoleBinding) bool {
				return current.Name == binding.Name
			})
			if i < 0 {
				if err := cl.Create(ctx, binding.DeepCopy()); err != nil {
					errs = append(errs, forPolicy(binding.Annotations, fmt.Errorf("creating ClusterRoleBinding %s in provider workspace %s: %w", binding.Name, cluster, err)))
				}
				continue
			}
			current := existing[cluster].ClusterRoleBindings[i]
			if equality.Semantic.DeepEqual(current.Subjects, binding.Subjects) {
				continue
			}
			updated := current.DeepCopy()
			updated.Subjects = binding.DeepCopy().Subjects
			if err := cl.Update(ctx, updated); err != nil {
				errs = append(errs, forPolicy(binding.Annotations, fmt.Errorf("updating ClusterRoleBinding %s in provider workspace %s: %w", binding.Name, cluster, err)))
			}
		}
		for _, binding := range existing[cluster].ClusterRoleBindings {
			if slices.ContainsFunc(objects.ClusterRoleBindings, func(wanted rbacv1.ClusterRoleBinding) bool {
				return wanted.Name == binding.Name
			}) {
				continue
			}
			if err := cl.Delete(ctx, &binding); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				errs = append(errs, fmt.Errorf("deleting ClusterRoleBinding %s in provider workspace %s: %w", binding.Name, cluster, err))
			}
		}
		for _, role := range existing[cluster].ClusterRoles {
			if slices.ContainsFunc(objects.ClusterRoles, func(wanted rbacv1.ClusterRole) bool {
				return wanted.Name == role.Name
			}) {
				continue
			}
			if err := cl.Delete(ctx, &role); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				errs = append(errs, fmt.Errorf("deleting ClusterRole %s in provider workspace %s: %w", role.Name, cluster, err))
			}
		}
	}
	return errors.Join(errs...)
}
