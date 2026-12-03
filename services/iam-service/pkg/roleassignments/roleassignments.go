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

// Package roleassignments implements role management on top of RoleAssignment
// resources. An assignment lives in the account workspace it governs and is
// projected into the configured authorization backend (Kubernetes RBAC or
// OpenFGA) by the authorization controller, so iam-service no longer writes
// to an authorization engine directly.
package roleassignments

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/invite"
	"go.platform-mesh.io/iam-service/pkg/roles"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// ManagedByLabel marks assignments created by iam-service.
const ManagedByLabel = "authz.platform-mesh.io/managed-by"

// ErrUnsupportedResource is returned for resources other than Accounts. Assignments
// govern a whole account workspace; namespace-level roles are not modelled.
var ErrUnsupportedResource = fmt.Errorf("the role assignment backend manages roles on core.platform-mesh.io Accounts only")

// Service manages roles as RoleAssignments.
type Service struct {
	clients        workspace.ClientFactory
	rolesRetriever roles.RolesRetriever
	inviter        *invite.Inviter
}

// New returns an assignment-backed role service.
func New(clients workspace.ClientFactory, idm invite.IDMUserChecker, rolesRetriever roles.RolesRetriever) *Service {
	return NewWithInviteClients(clients, clients, idm, rolesRetriever)
}

// NewWithInviteClients routes writes through the export serving each resource.
func NewWithInviteClients(clients, inviteClients workspace.ClientFactory, idm invite.IDMUserChecker, rolesRetriever roles.RolesRetriever) *Service {
	return &Service{clients: clients, rolesRetriever: rolesRetriever, inviter: invite.New(inviteClients, idm)}
}

// AssignmentName returns the deterministic name of the assignment for a user and role,
// so that repeated assignments are idempotent.
func AssignmentName(role, user string) string {
	return fmt.Sprintf("%s-%x", role, sha256.Sum256([]byte(user)))[:len(role)+1+16]
}

func supported(rctx graph.ResourceContext) error {
	if rctx.Group != "core.platform-mesh.io" || rctx.Kind != "Account" || rctx.Resource == nil || rctx.Resource.Name == "" {
		return ErrUnsupportedResource
	}
	return nil
}

func (s *Service) client(ctx context.Context, rctx graph.ResourceContext) (ctrlruntimeclient.Client, error) {
	path := invite.WorkspacePath(rctx)
	c, err := s.clients.New(ctx, multicluster.ClusterName(path))
	if err != nil {
		return nil, errors.Wrap(err, "failed to create workspace client for path %s", path)
	}
	return c, nil
}

func (s *Service) roleDefinitions(rctx graph.ResourceContext) (map[string]roles.RoleDefinition, []string, error) {
	definitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to get role definitions for group resource %s/%s", rctx.Group, rctx.Kind)
	}
	byID := make(map[string]roles.RoleDefinition, len(definitions))
	for _, d := range definitions {
		byID[d.ID] = d
	}
	return byID, roles.GetAvailableRoleIDs(definitions), nil
}

// activeAssignments lists assignments in the account workspace that are not being revoked.
func activeAssignments(ctx context.Context, c ctrlruntimeclient.Client) ([]pmauthorizationv1alpha1.RoleAssignment, error) {
	var list pmauthorizationv1alpha1.RoleAssignmentList
	if err := c.List(ctx, &list); err != nil {
		return nil, errors.Wrap(err, "failed to list RoleAssignments")
	}
	return slices.DeleteFunc(list.Items, func(g pmauthorizationv1alpha1.RoleAssignment) bool {
		return !g.DeletionTimestamp.IsZero() || g.Spec.Subject.Kind != "User"
	}), nil
}

// GetRoles returns the roles that can be assigned on the resource.
func (s *Service) GetRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error) {
	_, span := otel.GetTracerProvider().Tracer("").Start(ctx, "roleassignments.GetRoles")
	defer span.End()
	definitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get role definitions for group resource %s/%s", rctx.Group, rctx.Kind)
	}
	result := make([]*graph.Role, 0, len(definitions))
	for _, d := range definitions {
		result = append(result, &graph.Role{ID: d.ID, DisplayName: d.DisplayName, Description: d.Description})
	}
	return result, nil
}

// ListUsers returns the users holding an assignment in the account workspace,
// limited to roleFilters when given.
func (s *Service) ListUsers(ctx context.Context, rctx graph.ResourceContext, roleFilters []string) ([]*graph.UserRoles, error) {
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "roleassignments.ListUsers")
	defer span.End()
	if err := supported(rctx); err != nil {
		return nil, err
	}
	byID, available, err := s.roleDefinitions(rctx)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, rctx)
	if err != nil {
		return nil, err
	}
	assignments, err := activeAssignments(ctx, c)
	if err != nil {
		return nil, err
	}
	rolesByUser := map[string][]string{}
	var users []string
	for _, g := range assignments {
		role, user := g.Spec.RoleRef, g.Spec.Subject.Name
		if !slices.Contains(available, role) || (len(roleFilters) > 0 && !slices.Contains(roleFilters, role)) {
			continue
		}
		if _, seen := rolesByUser[user]; !seen {
			users = append(users, user)
		}
		if !slices.Contains(rolesByUser[user], role) {
			rolesByUser[user] = append(rolesByUser[user], role)
		}
	}
	slices.Sort(users)
	result := make([]*graph.UserRoles, 0, len(users))
	for _, user := range users {
		ur := &graph.UserRoles{User: &graph.User{Email: user}}
		for _, role := range rolesByUser[user] {
			d := byID[role]
			ur.Roles = append(ur.Roles, &graph.Role{ID: d.ID, DisplayName: d.DisplayName, Description: d.Description})
		}
		result = append(result, ur)
	}
	return result, nil
}

// CountUsersForRole counts the users holding roleID.
func (s *Service) CountUsersForRole(ctx context.Context, rctx graph.ResourceContext, roleID string) (int, error) {
	users, err := s.ListUsers(ctx, rctx, []string{roleID})
	if err != nil {
		return 0, err
	}
	return len(users), nil
}

// AssignRolesToUsers creates one assignment per user and role. Invited users are
// first invited through the identity provider, then granted by email.
func (s *Service) AssignRolesToUsers(ctx context.Context, rctx graph.ResourceContext, changes []*graph.UserRoleChange, invites []*graph.InviteInput) (*graph.RoleAssignmentResult, error) {
	log := logger.LoadLoggerFromContext(ctx).MustChildLoggerWithAttributes("group", rctx.Group, "kind", rctx.Kind)
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "roleassignments.AssignRolesToUsers")
	defer span.End()
	if err := supported(rctx); err != nil {
		return nil, err
	}
	_, available, err := s.roleDefinitions(rctx)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, rctx)
	if err != nil {
		return nil, err
	}
	existing, err := activeAssignments(ctx, c)
	if err != nil {
		return nil, err
	}

	type assignment struct{ user, role string }
	var wanted []assignment
	var errs []string
	for _, inv := range invites {
		if strings.TrimSpace(inv.Email) == "" {
			errs = append(errs, "invite email is required")
			continue
		}
		if err := s.inviter.EnsureInvited(ctx, inv.Email, rctx); err != nil {
			errs = append(errs, fmt.Sprintf("failed to create invite for user '%s': %v", sanitizeUserID(inv.Email), err))
			log.Warn().Err(err).Msg("Failed to create Invite for user, continuing with role assignment")
		}
		for _, role := range inv.Roles {
			wanted = append(wanted, assignment{inv.Email, role})
		}
	}
	for _, change := range changes {
		for _, role := range change.Roles {
			wanted = append(wanted, assignment{change.UserID, role})
		}
	}

	assigned := 0
	for _, a := range wanted {
		if !slices.Contains(available, a.role) {
			errs = append(errs, fmt.Sprintf("role '%s' is not allowed for user '%s'. Only roles %v are permitted", a.role, sanitizeUserID(a.user), available))
			continue
		}
		if slices.ContainsFunc(existing, func(g pmauthorizationv1alpha1.RoleAssignment) bool {
			return g.Spec.Subject.Name == a.user && g.Spec.RoleRef == a.role
		}) {
			log.Info().Str("role", a.role).Msg("Role already granted, skipping")
			continue
		}
		assignment := &pmauthorizationv1alpha1.RoleAssignment{
			ObjectMeta: metav1.ObjectMeta{Name: AssignmentName(a.role, a.user), Labels: map[string]string{ManagedByLabel: "iam-service"}},
			Spec: pmauthorizationv1alpha1.RoleAssignmentSpec{
				Subject: pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: a.user},
				RoleRef: a.role,
			},
		}
		if err := c.Create(ctx, assignment); err != nil {
			if apierrors.IsAlreadyExists(err) {
				var current pmauthorizationv1alpha1.RoleAssignment
				if getErr := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(assignment), &current); getErr == nil && current.DeletionTimestamp.IsZero() && current.Spec == assignment.Spec {
					continue
				}
			}
			errs = append(errs, fmt.Sprintf("failed to assign role '%s' to user '%s': %v", a.role, sanitizeUserID(a.user), err))
			log.Error().Err(err).Str("role", a.role).Msg("Failed to create RoleAssignment")
			continue
		}
		existing = append(existing, *assignment)
		assigned++
	}
	return &graph.RoleAssignmentResult{Success: len(errs) == 0, Errors: errs, AssignedCount: assigned}, nil
}

// RemoveRole deletes every assignment of the role to the user, including the
// creator assignment published by the account operator.
func (s *Service) RemoveRole(ctx context.Context, rctx graph.ResourceContext, input graph.RemoveRoleInput) (*graph.RoleRemovalResult, error) {
	log := logger.LoadLoggerFromContext(ctx).MustChildLoggerWithAttributes("group", rctx.Group, "kind", rctx.Kind)
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "roleassignments.RemoveRole")
	defer span.End()
	if err := supported(rctx); err != nil {
		return nil, err
	}
	_, available, err := s.roleDefinitions(rctx)
	if err != nil {
		msg := err.Error()
		return &graph.RoleRemovalResult{Success: false, Error: &msg}, nil
	}
	if !slices.Contains(available, input.Role) {
		msg := fmt.Sprintf("role '%s' is not allowed. Only roles %v are permitted", input.Role, available)
		return &graph.RoleRemovalResult{Success: false, Error: &msg}, nil
	}
	c, err := s.client(ctx, rctx)
	if err != nil {
		return nil, err
	}
	assignments, err := activeAssignments(ctx, c)
	if err != nil {
		msg := err.Error()
		return &graph.RoleRemovalResult{Success: false, Error: &msg}, nil
	}
	wasAssigned := false
	for i := range assignments {
		g := &assignments[i]
		if g.Spec.Subject.Name != input.UserID || g.Spec.RoleRef != input.Role {
			continue
		}
		wasAssigned = true
		if err := c.Delete(ctx, g, ctrlruntimeclient.Preconditions{UID: &g.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			msg := fmt.Sprintf("failed to remove role '%s' from user '%s': %v", input.Role, sanitizeUserID(input.UserID), err)
			return &graph.RoleRemovalResult{Success: false, Error: &msg, WasAssigned: true}, nil
		}
	}
	log.Info().Str("role", input.Role).Bool("wasAssigned", wasAssigned).Msg("Processed role removal")
	return &graph.RoleRemovalResult{Success: true, WasAssigned: wasAssigned}, nil
}

func sanitizeUserID(userID string) string {
	if len(userID) <= 3 {
		return userID
	}
	return userID[:3] + "***"
}
