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

package migrate

import (
	"context"
	"fmt"
	"slices"
	"strings"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const accountType = "core_platform-mesh_io_account"

type legacyRoleAssignment struct {
	namespace string
	role      string
	user      string
}

// Read each organization once, including links and assignees on different pages.
// Only an assignee reachable through an active role link is an assignment.
func (i *authorizationInventory) importRoles(ctx context.Context, client fga.OpenFGAServiceClient) error {
	i.expected = make(map[string]roleKeys)
	stores := make(map[string][]migrationAccount)
	for _, item := range i.accounts {
		stores[item.storeID] = append(stores[item.storeID], item)
	}
	for store, accounts := range stores {
		index, err := indexLegacyStore(ctx, client, store, accounts)
		if err != nil {
			return fmt.Errorf("reading OpenFGA store %s: %w", store, err)
		}
		for _, item := range accounts {
			assignments, err := index.assignments(item)
			if err != nil {
				return err
			}
			var keys roleKeys
			for _, assignment := range assignments {
				keys.add(assignment.namespace, assignment.role, rbacv1.UserKind, assignment.user)
				if err := assignment.ensureBinding(ctx, item.child); err != nil {
					return fmt.Errorf("importing roles in %s: %w", item.info.Path, err)
				}
			}
			i.expected[item.info.GeneratedClusterId] = keys
		}
	}
	return nil
}

type legacyStoreIndex struct {
	accountLinks   map[string][]*fga.TupleKey
	namespaceLinks map[string][]*fga.TupleKey
	assignees      map[string][]*fga.TupleKey
}

func indexLegacyStore(ctx context.Context, client fga.OpenFGAServiceClient, store string, workspaces []migrationAccount) (legacyStoreIndex, error) {
	index := legacyStoreIndex{
		accountLinks: make(map[string][]*fga.TupleKey), namespaceLinks: make(map[string][]*fga.TupleKey),
		assignees: make(map[string][]*fga.TupleKey),
	}
	accounts, clusters := make(map[string]bool), make(map[string]bool)
	for _, item := range workspaces {
		accounts[item.info.OriginClusterId+"/"+item.info.Name] = true
		clusters[item.info.GeneratedClusterId] = true
	}
	visit := func(tuple *fga.TupleKey) {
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
			cluster, namespace, role, ok := parseNamespaceRoleObject(roleObject)
			if !ok || !clusters[cluster] {
				return
			}
			if isAssignee {
				index.assignees[roleObject] = append(index.assignees[roleObject], tuple)
			} else if role == tuple.GetRelation() && "core_namespace:"+cluster+"/"+namespace == tuple.GetObject() {
				index.namespaceLinks[cluster] = append(index.namespaceLinks[cluster], tuple)
			}
			return
		}
		pieces := strings.Split(roleObject, "/")
		if len(pieces) != 4 || !strings.HasPrefix(pieces[0], "role:") || (pieces[3] != pmauthorization.Owner && pieces[3] != pmauthorization.Member) {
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
	}
	req := &fga.ReadRequest{StoreId: store, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY}
	for {
		response, err := client.Read(ctx, req)
		if err != nil {
			return legacyStoreIndex{}, err
		}
		for _, tuple := range response.GetTuples() {
			visit(tuple.GetKey())
		}
		req.ContinuationToken = response.GetContinuationToken()
		if req.ContinuationToken == "" {
			break
		}
	}
	return index, nil
}

func (index legacyStoreIndex) assignments(workspace migrationAccount) ([]legacyRoleAssignment, error) {
	id := workspace.info.OriginClusterId + "/" + workspace.info.Name
	var assignments []legacyRoleAssignment
	for _, link := range index.accountLinks[id] {
		roleObject := strings.TrimSuffix(link.GetUser(), "#assignee")
		role := link.GetRelation()
		expected := "role:" + accountType + "/" + id + "/" + role
		if roleObject != expected || (role != pmauthorization.Owner && role != pmauthorization.Member) {
			return nil, fmt.Errorf("legacy account role link %s uses an unsupported object type or relation", roleObject)
		}
		var err error
		assignments, err = appendLegacyAssignments(assignments, index.assignees[roleObject], link, "")
		if err != nil {
			return nil, err
		}
	}
	for _, link := range index.namespaceLinks[workspace.info.GeneratedClusterId] {
		roleObject := strings.TrimSuffix(link.GetUser(), "#assignee")
		_, namespace, _, _ := parseNamespaceRoleObject(roleObject)
		var err error
		assignments, err = appendLegacyAssignments(assignments, index.assignees[roleObject], link, namespace)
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

func parseNamespaceRoleObject(object string) (cluster, namespace, role string, ok bool) {
	parts := strings.Split(object, "/")
	if len(parts) != 4 || parts[0] != "role:core_namespace" || parts[1] == "" || len(validation.IsDNS1123Label(parts[2])) != 0 || (parts[3] != pmauthorization.Owner && parts[3] != pmauthorization.Member) {
		return "", "", "", false
	}
	return parts[1], parts[2], parts[3], true
}
