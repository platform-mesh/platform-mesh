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
	"strings"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

type namespaceRole struct {
	namespace string
	role      string
}

func (n namespaceRole) roleObject(cluster string) string {
	return fmt.Sprintf("role:core_namespace/%s/%s/%s", cluster, n.namespace, n.role)
}

func (n namespaceRole) link(cluster string) *fga.TupleKey {
	return &fga.TupleKey{
		User:     n.roleObject(cluster) + "#assignee",
		Relation: n.role,
		Object:   fmt.Sprintf("core_namespace:%s/%s", cluster, n.namespace),
	}
}

func (b *openFGA) syncNamespaces(ctx context.Context, store, cluster string, bindings []rbacv1.RoleBinding) error {
	if cluster == "" {
		return fmt.Errorf("AccountInfo does not identify the workspace for Namespace grants")
	}
	roles := make(map[namespaceRole]map[string]*fga.TupleKey)
	for i := range bindings {
		binding := &bindings[i]
		role, ok := pmauthorization.NamespaceRoleOf(binding)
		if !ok || !binding.DeletionTimestamp.IsZero() {
			continue
		}
		key := namespaceRole{namespace: binding.Namespace, role: role}
		if roles[key] == nil {
			roles[key] = make(map[string]*fga.TupleKey)
		}
		for _, subject := range binding.Subjects {
			tuple := &fga.TupleKey{User: "user:" + subject.Name, Relation: "assignee", Object: key.roleObject(cluster)}
			addSubject(ctx, roles[key], binding.Name, subject, tuple)
		}
	}

	b.namespaceMu.Lock()
	keys := b.workspaceNamespaceRoles(store, cluster)
	for key := range roles {
		keys[key] = struct{}{}
	}
	for key := range keys {
		if _, exists := roles[key]; !exists {
			roles[key] = nil
		}
	}
	b.namespaceMu.Unlock()

	var errs []error
	for key, desired := range roles {
		if err := b.syncRole(ctx, store, key.roleObject(cluster), key.link(cluster), desired); err != nil {
			errs = append(errs, fmt.Errorf("syncing Namespace %s %s role: %w", key.namespace, key.role, err))
		} else if desired == nil {
			b.namespaceMu.Lock()
			delete(b.namespaceIndex[store][cluster], key)
			b.namespaceMu.Unlock()
		}
	}
	return errors.Join(errs...)
}

// workspaceNamespaceRoles returns the index entry with namespaceMu held.
func (b *openFGA) workspaceNamespaceRoles(store, cluster string) map[namespaceRole]struct{} {
	if b.namespaceIndex == nil {
		b.namespaceIndex = make(map[string]map[string]map[namespaceRole]struct{})
	}
	if b.namespaceIndex[store] == nil {
		b.namespaceIndex[store] = make(map[string]map[namespaceRole]struct{})
	}
	if b.namespaceIndex[store][cluster] == nil {
		b.namespaceIndex[store][cluster] = make(map[namespaceRole]struct{})
	}
	return b.namespaceIndex[store][cluster]
}

const namespaceSweepInterval = 10 * time.Minute

// sweepNamespaces finds namespace role keys surviving a controller restart or
// interrupted write. Reconciliation still reads the current bindings and the
// exact role tuples before making any changes.
func (b *openFGA) sweepNamespaces(ctx context.Context, store string, active map[string]bool) ([]string, time.Duration, error) {
	b.namespaceMu.Lock()
	if len(active) == 0 {
		delete(b.namespaceIndex, store)
		delete(b.lastNamespaceSweep, store)
		b.namespaceMu.Unlock()
		return nil, 0, nil
	}
	next := time.Until(b.lastNamespaceSweep[store].Add(namespaceSweepInterval))
	b.namespaceMu.Unlock()
	if next > 0 {
		return nil, next, nil
	}
	discovered := make(map[string]map[namespaceRole]struct{})
	if err := b.forEachTuple(ctx, store, nil, func(tuple *fga.TupleKey) {
		object := tuple.GetObject()
		if tuple.GetRelation() != "assignee" {
			object = strings.TrimSuffix(tuple.GetUser(), "#assignee")
		}
		cluster, role, ok := parseNamespaceRoleObject(object)
		if !ok || !active[cluster] {
			return
		}
		link := role.link(cluster)
		if tuple.GetRelation() != "assignee" && (tuple.GetUser() != link.User || tuple.GetRelation() != link.Relation || tuple.GetObject() != link.Object) {
			return
		}
		if discovered[cluster] == nil {
			discovered[cluster] = make(map[namespaceRole]struct{})
		}
		discovered[cluster][role] = struct{}{}
	}); err != nil {
		return nil, 0, fmt.Errorf("discovering Namespace role tuples for store %s: %w", store, err)
	}

	b.namespaceMu.Lock()
	defer b.namespaceMu.Unlock()
	if b.lastNamespaceSweep == nil {
		b.lastNamespaceSweep = make(map[string]time.Time)
	}
	b.lastNamespaceSweep[store] = time.Now()
	for cluster := range b.namespaceIndex[store] {
		if !active[cluster] {
			delete(b.namespaceIndex[store], cluster)
		}
	}
	var affected []string
	for cluster, roles := range discovered {
		keys := b.workspaceNamespaceRoles(store, cluster)
		for role := range roles {
			keys[role] = struct{}{}
		}
		affected = append(affected, cluster)
	}
	return affected, namespaceSweepInterval, nil
}

func parseNamespaceRoleObject(object string) (string, namespaceRole, bool) {
	scope, ok := strings.CutPrefix(object, "role:core_namespace/")
	if !ok {
		return "", namespaceRole{}, false
	}
	cluster, rest, ok := strings.Cut(scope, "/")
	if !ok || cluster == "" {
		return "", namespaceRole{}, false
	}
	namespace, role, ok := strings.Cut(rest, "/")
	if !ok || (role != owner && role != member) || len(validation.IsDNS1123Label(namespace)) != 0 {
		return "", namespaceRole{}, false
	}
	return cluster, namespaceRole{namespace: namespace, role: role}, true
}
