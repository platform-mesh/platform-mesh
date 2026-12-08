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

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	ctrl "sigs.k8s.io/controller-runtime"
)

// FGA synchronizes account bindings into each organization's OpenFGA store.
type FGA struct {
	Client     fga.OpenFGAServiceClient
	ObjectType string
}

// DefaultObjectType is the OpenFGA type of a Platform Mesh account, the
// default of pm-openfga-operator's --fga-object-type.
const DefaultObjectType = "core_platform-mesh_io_account"

// ErrStorePending reports an account workspace whose organization store is not
// recorded in its AccountInfo yet.
var ErrStorePending = errors.New("the OpenFGA store of the organization is not recorded in AccountInfo yet")

// Account is an account as the organization's store knows it. The object is
// <type>:<origin>/<name>, where origin is the logical cluster holding the
// Account resource, i.e. the parent workspace.
type Account struct {
	StoreID string
	Origin  string
	Name    string
}

// AccountFromInfo reads the account of a workspace from its AccountInfo.
func AccountFromInfo(info *pmcorev1alpha1.AccountInfo) (Account, error) {
	a := Account{StoreID: info.Spec.FGA.Store.Id, Origin: info.Spec.Account.OriginClusterId, Name: info.Spec.Account.Name}
	if a.Origin == "" || a.Name == "" {
		return Account{}, fmt.Errorf("AccountInfo does not name the account yet")
	}
	if a.StoreID == "" {
		return Account{}, ErrStorePending
	}
	return a, nil
}

func (b *FGA) objectType() string {
	if b.ObjectType == "" {
		return DefaultObjectType
	}
	return b.ObjectType
}

// Tuples returns the two tuples main uses for a role assignment, the same ones
// iam-service writes (services/iam-service/pkg/fga/invite.go) and
// pm-openfga-operator writes for the creator (internal/fga/tuples.go):
//
//	user:<subject>                     assignee  role:<type>/<origin>/<name>/<role>
//	role:<type>/<origin>/<name>/<role>#assignee  <role>  <type>:<origin>/<name>
//
// The subject is the kcp username, as pm-openfga-authz-webhook checks it.
func (b *FGA) Tuples(a Account, subject, role string) (assignment, link *fga.TupleKey) {
	object := fmt.Sprintf("%s:%s/%s", b.objectType(), a.Origin, a.Name)
	roleObject := fmt.Sprintf("role:%s/%s/%s/%s", b.objectType(), a.Origin, a.Name, role)
	return &fga.TupleKey{User: "user:" + subject, Relation: "assignee", Object: roleObject},
		&fga.TupleKey{User: roleObject + "#assignee", Relation: role, Object: object}
}

// Sync reconciles both roles from a fresh workspace snapshot. Account lifecycle owns
// the account and parent tuples, while bindings own direct user assignees.
func (b *FGA) Sync(ctx context.Context, account Account, assignments []rbacv1.ClusterRoleBinding) error {
	desired := map[string]map[string]*fga.TupleKey{owner: {}, member: {}}
	for i := range assignments {
		binding := &assignments[i]
		role, ok := pmauthorization.RoleOf(binding)
		if !ok || !binding.DeletionTimestamp.IsZero() {
			continue
		}
		for _, subject := range binding.Subjects {
			if subject.Kind != rbacv1.UserKind || subject.Name == "" || subject.Name == "*" || strings.Contains(subject.Name, "#") {
				ctrl.LoggerFrom(ctx).Info("Skipping unsupported binding subject", "binding", binding.Name, "kind", subject.Kind)
				continue
			}
			tuple, _ := b.Tuples(account, subject.Name, role)
			desired[role][tuple.User] = tuple
		}
	}
	for _, role := range []string{owner, member} {
		if err := b.syncRole(ctx, account, role, desired[role]); err != nil {
			return fmt.Errorf("syncing %s role: %w", role, err)
		}
	}
	return nil
}

func (b *FGA) syncRole(ctx context.Context, account Account, role string, desired map[string]*fga.TupleKey) error {
	assignee, link := b.Tuples(account, "", role)
	existing, err := b.readTuples(ctx, account.StoreID, &fga.ReadRequestTupleKey{Object: assignee.Object, Relation: assignee.Relation})
	if err != nil {
		return err
	}
	keepLink := len(desired) > 0
	var deletes []*fga.TupleKeyWithoutCondition
	for _, tuple := range existing {
		user := tuple.GetUser()
		if !strings.HasPrefix(user, "user:") {
			keepLink = true
			continue
		}
		if _, keep := desired[user]; keep {
			delete(desired, user)
		} else {
			deletes = append(deletes, &fga.TupleKeyWithoutCondition{User: user, Relation: assignee.Relation, Object: assignee.Object})
		}
	}
	links, err := b.readTuples(ctx, account.StoreID, &fga.ReadRequestTupleKey{User: link.User, Relation: link.Relation, Object: link.Object})
	if err != nil {
		return err
	}
	writes := slices.Collect(maps.Values(desired))
	if keepLink && len(links) == 0 {
		writes = append(writes, link)
	}
	if !keepLink && len(links) > 0 {
		deletes = append(deletes, &fga.TupleKeyWithoutCondition{User: link.User, Relation: link.Relation, Object: link.Object})
	}
	return b.writeChanges(ctx, account.StoreID, deletes, writes)
}

func (b *FGA) readTuples(ctx context.Context, store string, key *fga.ReadRequestTupleKey) ([]*fga.TupleKey, error) {
	req := &fga.ReadRequest{StoreId: store, TupleKey: key, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY}
	var tuples []*fga.TupleKey
	for {
		response, err := b.Client.Read(ctx, req)
		if err != nil {
			return nil, err
		}
		for _, tuple := range response.GetTuples() {
			tuples = append(tuples, tuple.GetKey())
		}
		req.ContinuationToken = response.GetContinuationToken()
		if req.ContinuationToken == "" {
			return tuples, nil
		}
	}
}

// The default OpenFGA write limit is 100 combined additions and deletions.
func (b *FGA) writeChanges(ctx context.Context, store string, deletes []*fga.TupleKeyWithoutCondition, writes []*fga.TupleKey) error {
	const batchSize = 100
	for len(deletes)+len(writes) > 0 {
		req := &fga.WriteRequest{StoreId: store}
		remove := min(batchSize, len(deletes))
		add := min(batchSize-remove, len(writes))
		if remove > 0 {
			req.Deletes = &fga.WriteRequestDeletes{TupleKeys: deletes[:remove], OnMissing: "ignore"}
		}
		if add > 0 {
			req.Writes = &fga.WriteRequestWrites{TupleKeys: writes[:add], OnDuplicate: "ignore"}
		}
		if _, err := b.Client.Write(ctx, req); err != nil {
			return err
		}
		deletes, writes = deletes[remove:], writes[add:]
	}
	return nil
}
