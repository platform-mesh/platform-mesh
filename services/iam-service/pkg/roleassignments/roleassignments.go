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

// Package roleassignments manages Account and Namespace roles on labelled RBAC bindings.
package roleassignments

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/invite"
	"go.platform-mesh.io/iam-service/pkg/roles"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// ErrUnsupportedResource identifies a resource without binding-backed roles.
var ErrUnsupportedResource = fmt.Errorf("roles can be managed on Platform Mesh Accounts and Kubernetes Namespaces")

// Service manages Account and Namespace roles as labelled RBAC bindings.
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
	switch {
	case rctx.Group == "core.platform-mesh.io" && rctx.Kind == "Account":
	case rctx.Group == "" && rctx.Kind == "Namespace":
	default:
		return ErrUnsupportedResource
	}
	if rctx.Resource == nil || rctx.Resource.Name == "" || rctx.Resource.Namespace != nil {
		return ErrUnsupportedResource
	}
	return nil
}

// scope returns the namespace containing the assignments. Account bindings are cluster-scoped.
func scope(rctx graph.ResourceContext) string {
	if rctx.Kind == "Namespace" {
		return rctx.Resource.Name
	}
	return ""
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

type binding struct {
	object   ctrlruntimeclient.Object
	role     string
	subjects []rbacv1.Subject
}

func readBinding(obj ctrlruntimeclient.Object) binding {
	switch obj := obj.(type) {
	case *rbacv1.ClusterRoleBinding:
		role, _ := pmauthorization.RoleOf(obj)
		return binding{object: obj, role: role, subjects: obj.Subjects}
	case *rbacv1.RoleBinding:
		role, _ := pmauthorization.NamespaceRoleOf(obj)
		return binding{object: obj, role: role, subjects: obj.Subjects}
	default:
		return binding{}
	}
}

func createBinding(namespace, role, user string) binding {
	name := AssignmentName(role, user)
	if namespace != "" {
		return readBinding(pmauthorization.NewNamespaceBinding(namespace, name, role, user))
	}
	return readBinding(pmauthorization.NewBinding(name, role, user))
}

// activeAssignments lists bindings whose subjects currently hold the role.
func activeAssignments(ctx context.Context, c ctrlruntimeclient.Client, namespace string) ([]binding, error) {
	labels := ctrlruntimeclient.MatchingLabels{pmauthorization.ManagedLabel: "true"}
	var bindings []binding
	if namespace == "" {
		var list rbacv1.ClusterRoleBindingList
		if err := c.List(ctx, &list, labels); err != nil {
			return nil, errors.Wrap(err, "failed to list account role bindings")
		}
		for i := range list.Items {
			bindings = append(bindings, readBinding(&list.Items[i]))
		}
	} else {
		var list rbacv1.RoleBindingList
		if err := c.List(ctx, &list, labels, ctrlruntimeclient.InNamespace(namespace)); err != nil {
			return nil, errors.Wrap(err, "failed to list namespace role bindings")
		}
		for i := range list.Items {
			bindings = append(bindings, readBinding(&list.Items[i]))
		}
	}
	return slices.DeleteFunc(bindings, func(b binding) bool {
		return b.role == "" || !b.object.GetDeletionTimestamp().IsZero()
	}), nil
}

func userSubject(subject rbacv1.Subject, user string) bool {
	return subject.Kind == rbacv1.UserKind && subject.Name == user
}

func (b binding) assigns(role, user string) bool {
	return b.role != "" && b.role == role && b.object.GetDeletionTimestamp().IsZero() && slices.ContainsFunc(b.subjects, func(subject rbacv1.Subject) bool {
		return userSubject(subject, user)
	})
}

// GetRoles returns the roles that can be assigned on the resource.
func (s *Service) GetRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error) {
	if err := supported(rctx); err != nil {
		return nil, err
	}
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

// ListUsers returns the users holding an assignment on the requested resource,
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
	assignments, err := activeAssignments(ctx, c, scope(rctx))
	if err != nil {
		return nil, err
	}
	rolesByUser := map[string][]string{}
	var users []string
	for i := range assignments {
		binding := assignments[i]
		role := binding.role
		if !slices.Contains(available, role) || (len(roleFilters) > 0 && !slices.Contains(roleFilters, role)) {
			continue
		}
		for _, subject := range binding.subjects {
			if subject.Kind != rbacv1.UserKind {
				continue
			}
			user := subject.Name
			if _, seen := rolesByUser[user]; !seen {
				users = append(users, user)
			}
			if !slices.Contains(rolesByUser[user], role) {
				rolesByUser[user] = append(rolesByUser[user], role)
			}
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
	existing, err := activeAssignments(ctx, c, scope(rctx))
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
		if (a.role != pmauthorization.Owner && a.role != pmauthorization.Member) || !slices.Contains(available, a.role) {
			errs = append(errs, fmt.Sprintf("role '%s' is not allowed for user '%s'. Only roles %v are permitted", a.role, sanitizeUserID(a.user), available))
			continue
		}
		if slices.ContainsFunc(existing, func(b binding) bool {
			return b.assigns(a.role, a.user)
		}) {
			log.Info().Str("role", a.role).Msg("Role already granted, skipping")
			continue
		}
		assignment := createBinding(scope(rctx), a.role, a.user)
		obj := assignment.object
		labels := obj.GetLabels()
		labels[pmauthorization.ManagedByLabel] = "iam-service"
		obj.SetLabels(labels)
		if err := c.Create(ctx, obj); err != nil {
			if apierrors.IsAlreadyExists(err) {
				current := emptyBinding(obj)
				if getErr := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), current); getErr == nil && readBinding(current).assigns(a.role, a.user) {
					continue
				}
			}
			errs = append(errs, fmt.Sprintf("failed to assign role '%s' to user '%s': %v", a.role, sanitizeUserID(a.user), err))
			log.Error().Err(err).Str("role", a.role).Msg("Failed to create role binding")
			continue
		}
		existing = append(existing, assignment)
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
	assignments, err := activeAssignments(ctx, c, scope(rctx))
	if err != nil {
		msg := err.Error()
		return &graph.RoleRemovalResult{Success: false, Error: &msg}, nil
	}
	wasAssigned := false
	for i := range assignments {
		binding := assignments[i]
		if !binding.assigns(input.Role, input.UserID) {
			continue
		}
		wasAssigned = true
		if err := removeSubject(ctx, c, binding.object, input); err != nil {
			msg := fmt.Sprintf("failed to remove role '%s' from user '%s': %v", input.Role, sanitizeUserID(input.UserID), err)
			return &graph.RoleRemovalResult{Success: false, Error: &msg, WasAssigned: true}, nil
		}
	}
	log.Info().Str("role", input.Role).Bool("wasAssigned", wasAssigned).Msg("Processed role removal")
	return &graph.RoleRemovalResult{Success: true, WasAssigned: wasAssigned}, nil
}

// Re-read on conflict so another writer's subjects are preserved. The UID
// precondition keeps a newly created binding with the same name out of this removal.
func removeSubject(ctx context.Context, c ctrlruntimeclient.Client, obj ctrlruntimeclient.Object, input graph.RemoveRoleInput) error {
	uid := obj.GetUID()
	key := ctrlruntimeclient.ObjectKeyFromObject(obj)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := emptyBinding(obj)
		if err := c.Get(ctx, key, current); err != nil {
			return ctrlruntimeclient.IgnoreNotFound(err)
		}
		binding := readBinding(current)
		if current.GetUID() != uid || !binding.assigns(input.Role, input.UserID) {
			return nil
		}
		subjects := slices.DeleteFunc(binding.subjects, func(subject rbacv1.Subject) bool {
			return userSubject(subject, input.UserID)
		})
		if len(subjects) == 0 {
			version := current.GetResourceVersion()
			return ctrlruntimeclient.IgnoreNotFound(c.Delete(ctx, current, ctrlruntimeclient.Preconditions{UID: &uid, ResourceVersion: &version}))
		}
		switch current := current.(type) {
		case *rbacv1.ClusterRoleBinding:
			current.Subjects = subjects
		case *rbacv1.RoleBinding:
			current.Subjects = subjects
		}
		return ctrlruntimeclient.IgnoreNotFound(c.Update(ctx, current))
	})
}

func emptyBinding(obj ctrlruntimeclient.Object) ctrlruntimeclient.Object {
	if _, ok := obj.(*rbacv1.RoleBinding); ok {
		return &rbacv1.RoleBinding{}
	}
	return &rbacv1.ClusterRoleBinding{}
}

func sanitizeUserID(userID string) string {
	if len(userID) <= 3 {
		return userID
	}
	return userID[:3] + "***"
}
