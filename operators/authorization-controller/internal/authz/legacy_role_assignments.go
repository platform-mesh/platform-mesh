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
	"maps"
	"slices"
	"strings"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

type legacyRoleAssignment struct {
	namespace string
	role      string
	user      string
}

// ImportLegacyRoleAssignments copies assignments for a frozen workspace inventory.
// The caller supplies the inventory after quiescing the legacy writers.
func ImportLegacyRoleAssignments(ctx context.Context, client fga.OpenFGAServiceClient, objectType string, workspaces Workspaces, inventory []pmauthorization.LegacyWorkspace) error {
	if objectType == "" {
		objectType = DefaultObjectType
	}
	backend := &openFGA{client: client, objectType: objectType}
	stores := make(map[string][]pmauthorization.LegacyWorkspace)
	for _, workspace := range inventory {
		stores[workspace.StoreID] = append(stores[workspace.StoreID], workspace)
	}
	for _, store := range slices.Sorted(maps.Keys(stores)) {
		index, err := backend.indexLegacyStore(ctx, store, stores[store])
		if err != nil {
			return err
		}
		for _, workspace := range stores[store] {
			err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
				err := backend.importWorkspace(ctx, workspaces, workspace, index)
				if errors.Is(err, multicluster.ErrClusterNotFound) || errors.Is(err, errStorePending) {
					return false, nil
				}
				return err == nil, err
			})
			if err != nil {
				return fmt.Errorf("importing legacy role assignments for workspace %s: %w", workspace.Cluster, err)
			}
		}
	}
	return nil
}

func (b *openFGA) importWorkspace(ctx context.Context, workspaces Workspaces, workspace pmauthorization.LegacyWorkspace, index legacyStoreIndex) error {
	core, err := workspaces.Core(workspace.Cluster)
	if err != nil {
		return err
	}
	target, err := workspaces.Authorization(workspace.Cluster)
	if err != nil {
		return err
	}
	var info pmcorev1alpha1.AccountInfo
	if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		return err
	}
	if !info.DeletionTimestamp.IsZero() || info.Spec.Account.GeneratedClusterId != workspace.Cluster ||
		info.Spec.Account.OriginClusterId != workspace.Origin || info.Spec.Account.Name != workspace.Name {
		return fmt.Errorf("AccountInfo does not identify the account in the legacy inventory")
	}
	if info.Spec.FGA.Store.Id == "" {
		return errStorePending
	}
	if info.Spec.FGA.Store.Id != workspace.StoreID {
		return fmt.Errorf("AccountInfo refers to a different store than the legacy inventory")
	}
	assignments, err := b.legacyRoleAssignments(index, workspace)
	if err != nil {
		return err
	}
	for _, assignment := range assignments {
		if err := assignment.ensureBinding(ctx, target); err != nil {
			return err
		}
	}
	return nil
}

type legacyStoreIndex struct {
	accountLinks   map[string][]*fga.TupleKey
	namespaceLinks map[string][]*fga.TupleKey
	assignees      map[string][]*fga.TupleKey
}

func (b *openFGA) indexLegacyStore(ctx context.Context, store string, workspaces []pmauthorization.LegacyWorkspace) (legacyStoreIndex, error) {
	index := legacyStoreIndex{
		accountLinks: make(map[string][]*fga.TupleKey), namespaceLinks: make(map[string][]*fga.TupleKey),
		assignees: make(map[string][]*fga.TupleKey),
	}
	accounts, clusters := make(map[string]bool), make(map[string]bool)
	for _, item := range workspaces {
		accounts[item.Origin+"/"+item.Name] = true
		clusters[item.Cluster] = true
	}
	err := b.forEachTuple(ctx, store, nil, func(tuple *fga.TupleKey) {
		roleObject := tuple.GetObject()
		isAssignee := tuple.GetRelation() == "assignee"
		if !isAssignee {
			var ok bool
			roleObject, ok = strings.CutSuffix(tuple.GetUser(), "#assignee")
			if !ok {
				return
			}
		}
		if strings.HasPrefix(roleObject, "role:core_namespace/") {
			cluster, role, ok := parseNamespaceRoleObject(roleObject)
			if !ok || !clusters[cluster] {
				return
			}
			if isAssignee {
				index.assignees[roleObject] = append(index.assignees[roleObject], tuple)
			} else if link := role.link(cluster); link.Relation == tuple.GetRelation() && link.Object == tuple.GetObject() {
				index.namespaceLinks[cluster] = append(index.namespaceLinks[cluster], tuple)
			}
			return
		}
		pieces := strings.Split(roleObject, "/")
		if len(pieces) != 4 || !strings.HasPrefix(pieces[0], "role:") || (pieces[3] != owner && pieces[3] != member) {
			return
		}
		id := pieces[1] + "/" + pieces[2]
		if !accounts[id] {
			return
		}
		if isAssignee {
			index.assignees[roleObject] = append(index.assignees[roleObject], tuple)
		} else if tuple.GetObject() == strings.TrimPrefix(pieces[0], "role:")+":"+id {
			index.accountLinks[id] = append(index.accountLinks[id], tuple)
		}
	})
	if err != nil {
		return legacyStoreIndex{}, fmt.Errorf("reading legacy role assignments for store %s: %w", store, err)
	}
	return index, nil
}

func (b *openFGA) legacyRoleAssignments(index legacyStoreIndex, workspace pmauthorization.LegacyWorkspace) ([]legacyRoleAssignment, error) {
	id := workspace.Origin + "/" + workspace.Name
	var assignments []legacyRoleAssignment
	for _, link := range index.accountLinks[id] {
		roleObject := strings.TrimSuffix(link.GetUser(), "#assignee")
		role := link.GetRelation()
		expected := "role:" + b.objectType + "/" + id + "/" + role
		if roleObject != expected || (role != owner && role != member) {
			return nil, fmt.Errorf("legacy account role link %s uses an unsupported object type or relation", roleObject)
		}
		var err error
		assignments, err = appendLegacyAssignments(assignments, index.assignees[roleObject], link, "")
		if err != nil {
			return nil, err
		}
	}
	for _, link := range index.namespaceLinks[workspace.Cluster] {
		roleObject := strings.TrimSuffix(link.GetUser(), "#assignee")
		_, role, _ := parseNamespaceRoleObject(roleObject)
		var err error
		assignments, err = appendLegacyAssignments(assignments, index.assignees[roleObject], link, role.namespace)
		if err != nil {
			return nil, err
		}
	}
	return assignments, nil
}

func appendLegacyAssignments(assignments []legacyRoleAssignment, assignees []*fga.TupleKey, link *fga.TupleKey, namespace string) ([]legacyRoleAssignment, error) {
	for _, assignee := range assignees {
		user, ok := strings.CutPrefix(assignee.GetUser(), "user:")
		if _, err := pmauthorization.OpenFGAUser(user); !ok || err != nil || link.GetCondition() != nil ||
			assignee.GetCondition() != nil || assignee.Validate() != nil {
			return nil, fmt.Errorf("legacy assignee on %s cannot be represented as a user role binding", assignee.GetObject())
		}
		assignments = append(assignments, legacyRoleAssignment{namespace: namespace, role: link.GetRelation(), user: user})
	}
	return assignments, nil
}

func (assignment legacyRoleAssignment) ensureBinding(ctx context.Context, target ctrlruntimeclient.Client) error {
	name := pmauthorization.RoleAssignmentBindingName(assignment.role, assignment.user)
	var desired, current ctrlruntimeclient.Object
	if assignment.namespace == "" {
		desired = pmauthorization.NewBinding(name, assignment.role, assignment.user)
		current = &rbacv1.ClusterRoleBinding{}
	} else {
		desired = pmauthorization.NewNamespaceBinding(assignment.namespace, name, assignment.role, assignment.user)
		current = &rbacv1.RoleBinding{}
	}
	labels := desired.GetLabels()
	labels[pmauthorization.ManagedByLabel] = "authorization-migration"
	desired.SetLabels(labels)
	if err := target.Create(ctx, desired); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating role assignment binding %s: %w", ctrlruntimeclient.ObjectKeyFromObject(desired), err)
	}
	key := ctrlruntimeclient.ObjectKeyFromObject(desired)
	if err := target.Get(ctx, key, current); err != nil {
		return fmt.Errorf("verifying role assignment binding %s: %w", key, err)
	}

	var role string
	var subjects []rbacv1.Subject
	switch binding := current.(type) {
	case *rbacv1.ClusterRoleBinding:
		role, _ = pmauthorization.RoleOf(binding)
		subjects = binding.Subjects
	case *rbacv1.RoleBinding:
		role, _ = pmauthorization.NamespaceRoleOf(binding)
		subjects = binding.Subjects
	}
	if role != assignment.role || !current.GetDeletionTimestamp().IsZero() || !slices.Contains(subjects, rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: assignment.user}) {
		return fmt.Errorf("role assignment binding %s does not match the legacy role assignment", key)
	}
	return nil
}
