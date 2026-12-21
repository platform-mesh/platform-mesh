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

// syncNamespaces also finds roles for which the last RoleBinding disappeared
// while the controller was down. OpenFGA Read accepts an exact object or an
// unfiltered store scan for this lookup. Retain only role keys for this workspace.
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

	prefix := "role:core_namespace/" + cluster + "/"
	if err := b.forEachTuple(ctx, store, nil, func(tuple *fga.TupleKey) {
		// An assignee can exist without a link if a previous write was interrupted.
		object := tuple.GetObject()
		if tuple.GetRelation() != "assignee" {
			object = strings.TrimSuffix(tuple.GetUser(), "#assignee")
		}
		scope, ok := strings.CutPrefix(object, prefix)
		if !ok {
			return
		}
		namespace, role, ok := strings.Cut(scope, "/")
		if !ok || (role != owner && role != member) || len(validation.IsDNS1123Label(namespace)) != 0 {
			return
		}
		key := namespaceRole{namespace: namespace, role: role}
		if tuple.GetRelation() != "assignee" && (tuple.GetUser() != object+"#assignee" || tuple.GetRelation() != role || tuple.GetObject() != key.link(cluster).Object) {
			return
		}
		if _, exists := roles[key]; !exists {
			roles[key] = nil
		}
	}); err != nil {
		return fmt.Errorf("discovering Namespace role tuples: %w", err)
	}

	var errs []error
	for key, desired := range roles {
		if err := b.syncRole(ctx, store, key.roleObject(cluster), key.link(cluster), desired); err != nil {
			errs = append(errs, fmt.Errorf("syncing Namespace %s %s role: %w", key.namespace, key.role, err))
		}
	}
	return errors.Join(errs...)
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
