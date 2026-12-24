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
	"sync"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	ctrl "sigs.k8s.io/controller-runtime"
)

// FGA reconciles the role assignments of an account workspace in OpenFGA.
type FGA interface {
	Sync(context.Context, *pmcorev1alpha1.AccountInfo, []rbacv1.ClusterRoleBinding, []rbacv1.RoleBinding) error
}

type openFGA struct {
	client     fga.OpenFGAServiceClient
	objectType string

	namespaceMu        sync.Mutex
	namespaceIndex     map[string]map[string]map[namespaceRole]struct{}
	lastNamespaceSweep map[string]time.Time
}

// NewFGA creates an OpenFGA reconciler using the configured account object type.
func NewFGA(client fga.OpenFGAServiceClient, objectType string) FGA {
	if objectType == "" {
		objectType = DefaultObjectType
	}
	return &openFGA{client: client, objectType: objectType}
}

// DefaultObjectType is the OpenFGA type of a Platform Mesh account, the
// default of pm-openfga-operator's --fga-object-type.
const DefaultObjectType = "core_platform-mesh_io_account"

// errStorePending reports an account workspace whose organization store is not
// recorded in its AccountInfo yet.
var errStorePending = errors.New("the OpenFGA store of the organization is not recorded in AccountInfo yet")

// fgaAccount is an account as the organization's store knows it. The object is
// <type>:<origin>/<name>, where origin is the logical cluster holding the
// Account resource, i.e. the parent workspace.
type fgaAccount struct {
	StoreID string
	Origin  string
	Name    string
}

// accountFromInfo reads the account of a workspace from its AccountInfo.
func accountFromInfo(info *pmcorev1alpha1.AccountInfo) (fgaAccount, error) {
	a := fgaAccount{StoreID: info.Spec.FGA.Store.Id, Origin: info.Spec.Account.OriginClusterId, Name: info.Spec.Account.Name}
	if a.Origin == "" || a.Name == "" {
		return fgaAccount{}, fmt.Errorf("AccountInfo does not name the account yet")
	}
	if a.StoreID == "" {
		return fgaAccount{}, errStorePending
	}
	return a, nil
}

// tuples returns the assignee and the account role link used by the OpenFGA model.
//
//	user:<subject>                     assignee  role:<type>/<origin>/<name>/<role>
//	role:<type>/<origin>/<name>/<role>#assignee  <role>  <type>:<origin>/<name>
//
// The subject is the kcp username, as pm-openfga-authz-webhook checks it.
func (b *openFGA) tuples(a fgaAccount, subject, role string) (assignment, link *fga.TupleKey) {
	object := fmt.Sprintf("%s:%s/%s", b.objectType, a.Origin, a.Name)
	roleObject := fmt.Sprintf("role:%s/%s/%s/%s", b.objectType, a.Origin, a.Name, role)
	return &fga.TupleKey{User: "user:" + subject, Relation: "assignee", Object: roleObject},
		&fga.TupleKey{User: roleObject + "#assignee", Relation: role, Object: object}
}

// Sync reconciles both roles from a fresh workspace snapshot. Account lifecycle owns
// the account and parent tuples, while bindings own direct user assignees.
func (b *openFGA) Sync(ctx context.Context, info *pmcorev1alpha1.AccountInfo, assignments []rbacv1.ClusterRoleBinding, namespaceBindings []rbacv1.RoleBinding) error {
	account, err := accountFromInfo(info)
	if err != nil {
		return err
	}
	desired := map[string]map[string]*fga.TupleKey{owner: {}, member: {}}
	for i := range assignments {
		binding := &assignments[i]
		role, ok := pmauthorization.RoleOf(binding)
		if !ok || !binding.DeletionTimestamp.IsZero() {
			continue
		}
		for _, subject := range binding.Subjects {
			tuple, _ := b.tuples(account, subject.Name, role)
			addSubject(ctx, desired[role], binding.Name, subject, tuple)
		}
	}
	var errs []error
	for _, role := range []string{owner, member} {
		assignee, link := b.tuples(account, "", role)
		if err := b.syncRole(ctx, account.StoreID, assignee.Object, link, desired[role]); err != nil {
			errs = append(errs, fmt.Errorf("syncing %s role: %w", role, err))
		}
	}
	if err := b.syncNamespaces(ctx, account.StoreID, info.Spec.Account.GeneratedClusterId, namespaceBindings); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func addSubject(ctx context.Context, desired map[string]*fga.TupleKey, binding string, subject rbacv1.Subject, tuple *fga.TupleKey) {
	if subject.Kind != rbacv1.UserKind {
		ctrl.LoggerFrom(ctx).Info("Skipping unsupported binding subject", "binding", binding, "kind", subject.Kind)
		return
	}
	user, err := pmauthorization.OpenFGAUser(subject.Name)
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("Skipping unsupported OpenFGA user", "binding", binding, "reason", err.Error())
		return
	}
	tuple.User = user
	if err := tuple.Validate(); err != nil {
		ctrl.LoggerFrom(ctx).Info("Skipping unsupported OpenFGA user", "binding", binding, "reason", err.Error())
		return
	}
	desired[tuple.User] = tuple
}

func (b *openFGA) syncRole(ctx context.Context, store, roleObject string, link *fga.TupleKey, desired map[string]*fga.TupleKey) error {
	existing, err := b.readTuples(ctx, store, &fga.ReadRequestTupleKey{Object: roleObject, Relation: "assignee"})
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
			deletes = append(deletes, &fga.TupleKeyWithoutCondition{User: user, Relation: "assignee", Object: roleObject})
		}
	}
	links, err := b.readTuples(ctx, store, &fga.ReadRequestTupleKey{User: link.User, Relation: link.Relation, Object: link.Object})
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
	return b.writeChanges(ctx, store, deletes, writes)
}

func (b *openFGA) readTuples(ctx context.Context, store string, key *fga.ReadRequestTupleKey) ([]*fga.TupleKey, error) {
	var tuples []*fga.TupleKey
	err := b.forEachTuple(ctx, store, key, func(tuple *fga.TupleKey) {
		tuples = append(tuples, tuple)
	})
	return tuples, err
}

func (b *openFGA) forEachTuple(ctx context.Context, store string, key *fga.ReadRequestTupleKey, visit func(*fga.TupleKey)) error {
	req := &fga.ReadRequest{StoreId: store, TupleKey: key, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY}
	for {
		response, err := b.client.Read(ctx, req)
		if err != nil {
			return err
		}
		for _, tuple := range response.GetTuples() {
			visit(tuple.GetKey())
		}
		req.ContinuationToken = response.GetContinuationToken()
		if req.ContinuationToken == "" {
			return nil
		}
	}
}

// The default OpenFGA write limit is 100 combined additions and deletions.
func (b *openFGA) writeChanges(ctx context.Context, store string, deletes []*fga.TupleKeyWithoutCondition, writes []*fga.TupleKey) error {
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
		if _, err := b.client.Write(ctx, req); err != nil {
			return err
		}
		deletes, writes = deletes[remove:], writes[add:]
	}
	return nil
}
