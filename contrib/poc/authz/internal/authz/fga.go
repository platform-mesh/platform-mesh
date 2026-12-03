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
	"strings"

	fga "github.com/openfga/api/proto/openfga/v1"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// FGA projects RoleAssignments into each organization's OpenFGA store.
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

func validateRoleAssignment(g *pmauthorizationv1alpha1.RoleAssignment) error {
	if g.UID == "" {
		return fmt.Errorf("assignment must be persisted before projection")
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
	var assignments pmauthorizationv1alpha1.RoleAssignmentList
	if err := c.List(ctx, &assignments); err != nil {
		return shared, err
	}
	for _, other := range assignments.Items {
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
