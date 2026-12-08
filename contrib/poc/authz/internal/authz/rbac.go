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
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const ManagedLabel = pmauthorization.ManagedLabel
const notExpressibleAnnotation = pmauthorization.GroupName + "/not-expressible"

func managedLabels() map[string]string { return map[string]string{ManagedLabel: "true"} }

type RBAC struct{ Client ctrlruntimeclient.Client }

// EnsureRoles writes both account roles even when there are no assignments.
func (b *RBAC) EnsureRoles(ctx context.Context, catalog Catalog) error {
	for _, role := range []string{owner, member} {
		clusterRole := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: pmauthorization.RoleName(role)}}
		if err := ensureRBACObject(ctx, b.Client, clusterRole, func() error {
			clusterRole.Labels = managedLabels()
			clusterRole.Rules = catalog.Rules[role]
			if len(catalog.NotExpressible) == 0 {
				delete(clusterRole.Annotations, notExpressibleAnnotation)
			} else {
				if clusterRole.Annotations == nil {
					clusterRole.Annotations = map[string]string{}
				}
				clusterRole.Annotations[notExpressibleAnnotation] = strings.Join(catalog.NotExpressible, ", ")
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// A virtual workspace can briefly hide a just-created object until its claim
// selector sees it. Re-read before retrying concurrent updates or creates.
func ensureRBACObject(ctx context.Context, c ctrlruntimeclient.Client, obj ctrlruntimeclient.Object, mutate controllerutil.MutateFn) error {
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		_, err := controllerutil.CreateOrUpdate(ctx, c, obj, mutate)
		return err
	})
}

// accountVerbs mirror the core module's relations on the Account object itself.
var accountVerbs = map[string][]string{
	member: {"get", "update", "patch"},
	owner:  {"get", "update", "patch", "delete"},
}

// ApplyAccount synchronizes the bindings and rules for a child Account in its parent workspace.
func (b *RBAC) ApplyAccount(ctx context.Context, account *pmcorev1alpha1.Account, assignments []rbacv1.ClusterRoleBinding) error {
	for _, role := range []string{owner, member} {
		name := "platform-mesh:account:" + account.Name + ":" + role
		clusterRole := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}}
		binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name}}
		subjects := rbacSubjects(assignments, role)
		if len(subjects) == 0 {
			if err := errors.Join(ctrlruntimeclient.IgnoreNotFound(b.Client.Delete(ctx, binding)), ctrlruntimeclient.IgnoreNotFound(b.Client.Delete(ctx, clusterRole))); err != nil {
				return err
			}
			continue
		}
		ownerRef := []metav1.OwnerReference{{APIVersion: pmcorev1alpha1.SchemeGroupVersion.String(), Kind: "Account", Name: account.Name, UID: account.UID}}
		if err := ensureRBACObject(ctx, b.Client, clusterRole, func() error {
			clusterRole.Labels = managedLabels()
			clusterRole.OwnerReferences = ownerRef
			clusterRole.Rules = []rbacv1.PolicyRule{
				{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
				{APIGroups: []string{pmcorev1alpha1.GroupName}, Resources: []string{"accounts"}, ResourceNames: []string{account.Name}, Verbs: accountVerbs[role]},
			}
			return nil
		}); err != nil {
			return err
		}
		if err := ensureRBACObject(ctx, b.Client, binding, func() error {
			binding.Labels = managedLabels()
			binding.OwnerReferences = ownerRef
			binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
			binding.Subjects = subjects
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func rbacSubjects(assignments []rbacv1.ClusterRoleBinding, role string) []rbacv1.Subject {
	var subjects []rbacv1.Subject
	for i := range assignments {
		binding := &assignments[i]
		if got, ok := pmauthorization.RoleOf(binding); !ok || got != role || !binding.DeletionTimestamp.IsZero() {
			continue
		}
		for _, subject := range binding.Subjects {
			if subject.Kind == rbacv1.UserKind || subject.Kind == rbacv1.GroupKind {
				subjects = append(subjects, subject)
			}
		}
	}
	return uniqueSubjects(subjects)
}

func uniqueSubjects(subjects []rbacv1.Subject) []rbacv1.Subject {
	slices.SortFunc(subjects, func(a, b rbacv1.Subject) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.APIGroup, b.APIGroup), cmp.Compare(a.Namespace, b.Namespace))
	})
	return slices.Compact(subjects)
}
