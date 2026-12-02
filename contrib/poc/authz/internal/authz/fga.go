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
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	language "github.com/openfga/language/pkg/go/transformer"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Model mirrors the upstream account roles: owner is inherited by descendant
// workspaces, member is local and implied by owner.
const Model = `model
 schema 1.1
type user
type grant
 relations
  define assignee: [user]
type binding
 relations
  define consumer: [workspace]
type export
 relations
  define bind: [binding#consumer]
type workspace
 relations
  define parent: [workspace]
  define owner: [grant#assignee] or owner from parent
  define member: [grant#assignee] or owner
`

// FGA owns a dedicated experimental store; it never changes legacy stores.
type FGA struct {
	ObjectType       string
	Client           fga.OpenFGAServiceClient
	StoreID, ModelID string
	mu               sync.Mutex
}

// NewFGA initializes the dedicated PoC store and pins an immutable model.
func NewFGA(ctx context.Context, c fga.OpenFGAServiceClient, storeName string) (*FGA, error) {
	b := &FGA{Client: c}
	token := ""
	for {
		stores, err := c.ListStores(ctx, &fga.ListStoresRequest{ContinuationToken: token})
		if err != nil {
			return nil, err
		}
		for _, s := range stores.Stores {
			if s.Name == storeName {
				if b.StoreID != "" {
					return nil, fmt.Errorf("ambiguous PoC store name")
				}
				b.StoreID = s.Id
			}
		}
		token = stores.ContinuationToken
		if token == "" {
			break
		}
	}
	if b.StoreID == "" {
		s, err := c.CreateStore(ctx, &fga.CreateStoreRequest{Name: storeName})
		if err != nil {
			return nil, err
		}
		b.StoreID = s.Id
	}
	model, err := language.TransformDSLToProto(Model)
	if err != nil {
		return nil, err
	}
	// A model is immutable; this command pins all writes/checks to its model ID.
	res, err := c.WriteAuthorizationModel(ctx, &fga.WriteAuthorizationModelRequest{StoreId: b.StoreID, SchemaVersion: model.SchemaVersion, TypeDefinitions: model.TypeDefinitions})
	if err != nil {
		return nil, err
	}
	b.ModelID = res.AuthorizationModelId
	return b, nil
}

// LoadFGA opens an already initialized PoC store without changing its model.
func LoadFGA(ctx context.Context, c fga.OpenFGAServiceClient, name string) (*FGA, error) {
	b := &FGA{Client: c}
	token := ""
	for {
		stores, err := c.ListStores(ctx, &fga.ListStoresRequest{ContinuationToken: token})
		if err != nil {
			return nil, err
		}
		for _, store := range stores.Stores {
			if store.Name == name {
				if b.StoreID != "" {
					return nil, fmt.Errorf("ambiguous PoC store name")
				}
				b.StoreID = store.Id
			}
		}
		token = stores.ContinuationToken
		if token == "" {
			break
		}
	}
	if b.StoreID == "" {
		return nil, fmt.Errorf("waiting for projection controller to initialize PoC store")
	}
	models, err := c.ReadAuthorizationModels(ctx, &fga.ReadAuthorizationModelsRequest{StoreId: b.StoreID})
	if err != nil {
		return nil, err
	}
	if len(models.AuthorizationModels) == 0 {
		return nil, fmt.Errorf("PoC store has no model")
	}
	b.ModelID = models.AuthorizationModels[0].Id
	return b, nil
}

func userKey(name string) string { return fmt.Sprintf("user:%x", sha256.Sum256([]byte(name))) }
func workspaceKey(name string) string {
	return fmt.Sprintf("workspace:%x", sha256.Sum256([]byte(name)))
}

// syncTuple performs a desired-state operation, so retries after unknown write
// outcomes remain safe. Writes are serialized inside the PoC process.
func (b *FGA) syncTuple(ctx context.Context, key *fga.TupleKey, active bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	read, err := b.Client.Read(ctx, &fga.ReadRequest{StoreId: b.StoreID, TupleKey: &fga.ReadRequestTupleKey{User: key.User, Relation: key.Relation, Object: key.Object}, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY})
	if err != nil {
		return err
	}
	exists := len(read.Tuples) > 0
	if exists == active {
		return nil
	}
	req := &fga.WriteRequest{StoreId: b.StoreID, AuthorizationModelId: b.ModelID}
	if active {
		req.Writes = &fga.WriteRequestWrites{TupleKeys: []*fga.TupleKey{key}}
	} else {
		req.Deletes = &fga.WriteRequestDeletes{TupleKeys: []*fga.TupleKeyWithoutCondition{{User: key.User, Relation: key.Relation, Object: key.Object}}}
	}
	_, err = b.Client.Write(ctx, req)
	return err
}

// Apply reconciles a grant without affecting other grants for the same subject.
func (b *FGA) Apply(ctx context.Context, g *pmcorev1alpha1.AuthorizationGrant, workspace string) error {
	if err := Validate(g); err != nil {
		return err
	}
	relation := g.Spec.RoleRef
	grant := "grant:" + string(g.UID)
	active := g.DeletionTimestamp.IsZero()
	assignment := &fga.TupleKey{User: userKey(g.Spec.Subject.Name), Relation: "assignee", Object: grant}
	permission := &fga.TupleKey{User: grant + "#assignee", Relation: relation, Object: workspaceKey(workspace)}
	// Remove the effective permission before removing its assignment on revocation.
	if !active {
		if err := b.syncTuple(ctx, permission, false); err != nil {
			return err
		}
		return b.syncTuple(ctx, assignment, false)
	}
	if err := b.syncTuple(ctx, assignment, true); err != nil {
		return err
	}
	return b.syncTuple(ctx, permission, true)
}

// Parent records account topology for owner inheritance.
func (b *FGA) Parent(ctx context.Context, child, parent string) error {
	return b.syncTuple(ctx, &fga.TupleKey{Object: workspaceKey(child), Relation: "parent", User: workspaceKey(parent)}, true)
}

// Check evaluates a portable role in the target logical workspace.
func (b *FGA) Check(ctx context.Context, user, workspace, relation string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := b.Client.Check(ctx, &fga.CheckRequest{StoreId: b.StoreID, AuthorizationModelId: b.ModelID, TupleKey: &fga.CheckRequestTupleKey{User: userKey(user), Object: workspaceKey(workspace), Relation: relation}, Consistency: fga.ConsistencyPreference_HIGHER_CONSISTENCY})
	if err != nil {
		return false, err
	}
	return res.Allowed, nil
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

func validateRoleAssignment(g *pmauthorizationv1alpha1.RoleAssignment) error {
	if g.UID == "" {
		return fmt.Errorf("grant must be persisted before projection")
	}
	if g.Spec.Subject.Kind != "User" || g.Spec.Subject.Name == "" || g.Spec.Subject.Name == "*" || strings.Contains(g.Spec.Subject.Name, "#") {
		return fmt.Errorf("only a non-empty canonical User is supported")
	}
	if g.Spec.RoleRef != pmauthorizationv1alpha1.RoleAssignmentRoleOwner && g.Spec.RoleRef != pmauthorizationv1alpha1.RoleAssignmentRoleMember {
		return fmt.Errorf("unsupported role %q", g.Spec.RoleRef)
	}
	return nil
}

// sharedRoleAssignmentTuples records which tuples another RoleAssignment still needs.
type sharedRoleAssignmentTuples struct {
	Assignment bool
	RoleLink   bool
}

// An active RoleAssignment with the projection finalizer keeps the role link.
// If the subject also matches, it keeps the user assignment tuple.
func sharedTuples(ctx context.Context, c ctrlruntimeclient.Reader, g *pmauthorizationv1alpha1.RoleAssignment) (sharedRoleAssignmentTuples, error) {
	var shared sharedRoleAssignmentTuples
	var grants pmauthorizationv1alpha1.RoleAssignmentList
	if err := c.List(ctx, &grants); err != nil {
		return shared, err
	}
	for _, other := range grants.Items {
		if other.UID == g.UID || !slices.Contains(other.Finalizers, pmauthorizationv1alpha1.RoleAssignmentFinalizer) || !other.DeletionTimestamp.IsZero() || other.Spec.RoleRef != g.Spec.RoleRef {
			continue
		}
		shared.RoleLink = true
		if other.Spec.Subject == g.Spec.Subject {
			shared.Assignment = true
		}
	}
	return shared, nil
}

func (b *FGA) ApplyRoleAssignment(ctx context.Context, a Account, g *pmauthorizationv1alpha1.RoleAssignment, workspace ctrlruntimeclient.Reader) error {
	if err := validateRoleAssignment(g); err != nil {
		return err
	}
	assignment, link := b.Tuples(a, g.Spec.Subject.Name, g.Spec.RoleRef)
	req := &fga.WriteRequest{StoreId: a.StoreID}
	if g.DeletionTimestamp.IsZero() {
		req.Writes = &fga.WriteRequestWrites{TupleKeys: []*fga.TupleKey{link, assignment}, OnDuplicate: "ignore"}
	} else {
		shared, err := sharedTuples(ctx, workspace, g)
		if err != nil {
			return fmt.Errorf("listing workspace role assignments: %w", err)
		}
		if shared.Assignment {
			return nil
		}
		deletes := []*fga.TupleKeyWithoutCondition{{User: assignment.User, Relation: assignment.Relation, Object: assignment.Object}}
		if !shared.RoleLink {
			deletes = append(deletes, &fga.TupleKeyWithoutCondition{User: link.User, Relation: link.Relation, Object: link.Object})
		}
		req.Deletes = &fga.WriteRequestDeletes{TupleKeys: deletes, OnMissing: "ignore"}
	}
	_, err := b.Client.Write(ctx, req)
	return err
}
