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
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmcontext "go.platform-mesh.io/golang-commons/context"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/invite"
	"go.platform-mesh.io/iam-service/pkg/roles"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/util/retry"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// ErrUnsupportedResource identifies a resource without binding-backed roles.
var ErrUnsupportedResource = fmt.Errorf("roles can be managed on Platform Mesh Accounts and Kubernetes Namespaces")

// Service manages Account and Namespace roles as labelled RBAC bindings.
type Service struct {
	clients        workspace.ClientFactory
	coreClients    workspace.ClientFactory
	rolesRetriever roles.RolesRetriever
	inviter        *invite.Inviter
}

// New routes role binding and invite writes through their respective exports.
func New(clients, inviteClients, coreClients workspace.ClientFactory, idm invite.IDMUserChecker, rolesRetriever roles.RolesRetriever) *Service {
	return &Service{clients: clients, coreClients: coreClients, rolesRetriever: rolesRetriever, inviter: invite.New(inviteClients, idm)}
}

// AssignmentName returns the deterministic name of the assignment for a user and role,
// so that repeated assignments are idempotent.
func AssignmentName(role, user string) string {
	return pmauthorization.RoleAssignmentBindingName(role, user)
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

// organizationUsesOpenFGA looks up the Store published by the organization
// initializer. A Ready organization without a Store uses native RBAC.
func (s *Service) organizationUsesOpenFGA(ctx context.Context, rctx graph.ResourceContext) (bool, error) {
	if s.coreClients == nil {
		return false, fmt.Errorf("organization authorization is unavailable")
	}
	c, err := s.coreClients.New(ctx, multicluster.ClusterName(invite.WorkspacePath(rctx)))
	if err != nil {
		return false, err
	}
	var info pmcorev1alpha1.AccountInfo
	accountKey := ctrlruntimeclient.ObjectKey{Name: "account"}
	if err := c.Get(ctx, accountKey, &info); err != nil {
		return false, err
	}
	org := info.Spec.Organization.GeneratedClusterId
	if org == "" {
		return false, fmt.Errorf("the organization has not been published in AccountInfo")
	}
	orgClient, err := s.coreClients.New(ctx, multicluster.ClusterName(org))
	if err != nil {
		return false, err
	}
	var workspace kcpcorev1alpha1.LogicalCluster
	if err := orgClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "cluster"}, &workspace); err != nil {
		return false, err
	}
	if workspace.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady || !workspace.DeletionTimestamp.IsZero() {
		return false, fmt.Errorf("the organization workspace is not ready")
	}
	var organization pmcorev1alpha1.AccountInfo
	if err := orgClient.Get(ctx, accountKey, &organization); err != nil {
		return false, err
	}
	return organization.Spec.FGA.Store.Id != "", nil
}

func (s *Service) availableRoles(rctx graph.ResourceContext) ([]string, error) {
	definitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get role definitions for group resource %s/%s", rctx.Group, rctx.Kind)
	}
	return roles.GetAvailableRoleIDs(definitions), nil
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

// maxAccountDepth bounds the walk up the account tree against a cycle in AccountInfo.
const maxAccountDepth = 64

// GetMyRoles returns the roles the authenticated user holds on the resource.
// Owners of an account own its namespaces and descendant accounts, members of an
// account are members of its namespaces, and every owner is also a member.
func (s *Service) GetMyRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error) {
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "roleassignments.GetMyRoles")
	defer span.End()
	webToken, err := pmcontext.GetWebTokenFromContext(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get web token from context")
	}
	definitions, err := s.GetRoles(ctx, rctx)
	if err != nil {
		return nil, err
	}
	held, err := s.heldRoles(ctx, rctx, webToken.Mail)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(definitions, func(role *graph.Role) bool { return !held.Has(role.ID) }), nil
}

func (s *Service) heldRoles(ctx context.Context, rctx graph.ResourceContext, user string) (sets.Set[string], error) {
	held := sets.New[string]()
	if user == "" {
		return held, nil
	}
	c, err := s.client(ctx, rctx)
	if err != nil {
		return nil, err
	}
	scopes := []string{""}
	if namespace := scope(rctx); namespace != "" {
		scopes = append(scopes, namespace)
	}
	for _, namespace := range scopes {
		assignments, err := activeAssignments(ctx, c, namespace)
		if err != nil {
			return nil, err
		}
		for _, b := range assignments {
			if b.assigns(b.role, user) {
				held.Insert(b.role)
			}
		}
	}
	if !held.Has(pmauthorization.Owner) {
		owner, err := s.ownsAncestor(ctx, invite.WorkspacePath(rctx), user)
		if err != nil {
			return nil, err
		}
		if owner {
			held.Insert(pmauthorization.Owner)
		}
	}
	if held.Has(pmauthorization.Owner) {
		held.Insert(pmauthorization.Member)
	}
	return held, nil
}

// ownsAncestor reports whether the user owns an account above the given account workspace.
func (s *Service) ownsAncestor(ctx context.Context, workspacePath, user string) (bool, error) {
	if s.coreClients == nil {
		return false, fmt.Errorf("account hierarchy is unavailable")
	}
	current := workspacePath
	for range maxAccountDepth {
		core, err := s.coreClients.New(ctx, multicluster.ClusterName(current))
		if err != nil {
			return false, errors.Wrap(err, "failed to create workspace client for %s", current)
		}
		var info pmcorev1alpha1.AccountInfo
		if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
			return false, errors.Wrap(err, "failed to get account info in %s", current)
		}
		parent := info.Spec.ParentAccount
		if parent == nil || parent.GeneratedClusterId == "" {
			return false, nil
		}
		current = parent.GeneratedClusterId
		c, err := s.clients.New(ctx, multicluster.ClusterName(current))
		if err != nil {
			return false, errors.Wrap(err, "failed to create workspace client for %s", current)
		}
		assignments, err := activeAssignments(ctx, c, "")
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(assignments, func(b binding) bool { return b.assigns(pmauthorization.Owner, user) }) {
			return true, nil
		}
	}
	return false, fmt.Errorf("account tree deeper than %d", maxAccountDepth)
}

// UsersWithRoleCounts groups the filtered users and independent role totals.
type UsersWithRoleCounts struct {
	Users      []*graph.UserRoles
	RoleCounts []*graph.RoleCount
}

// ListUsersWithRoleCounts reads one binding snapshot for both the user list and
// the requested totals. Multiple bindings for the same user and role count once.
func (s *Service) ListUsersWithRoleCounts(ctx context.Context, rctx graph.ResourceContext, roleFilters, countRoleFilters []string) (*UsersWithRoleCounts, error) {
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "roleassignments.ListUsersWithRoleCounts")
	defer span.End()
	definitions, err := s.GetRoles(ctx, rctx)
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

	usersByRole := make(map[string]sets.Set[string])
	for _, b := range assignments {
		if usersByRole[b.role] == nil {
			usersByRole[b.role] = sets.New[string]()
		}
		for _, subject := range b.subjects {
			if subject.Kind == rbacv1.UserKind {
				usersByRole[b.role].Insert(subject.Name)
			}
		}
	}

	result := &UsersWithRoleCounts{}
	rolesByUser := make(map[string][]*graph.Role)
	for _, role := range definitions {
		users := usersByRole[role.ID]
		if slices.Contains(countRoleFilters, role.ID) {
			result.RoleCounts = append(result.RoleCounts, &graph.RoleCount{Role: role, Count: len(users)})
		}
		if len(roleFilters) > 0 && !slices.Contains(roleFilters, role.ID) {
			continue
		}
		for user := range users {
			rolesByUser[user] = append(rolesByUser[user], role)
		}
	}
	result.Users = make([]*graph.UserRoles, 0, len(rolesByUser))
	for _, user := range slices.Sorted(maps.Keys(rolesByUser)) {
		result.Users = append(result.Users, &graph.UserRoles{User: &graph.User{Email: user}, Roles: rolesByUser[user]})
	}
	return result, nil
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
	available, err := s.availableRoles(rctx)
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
	organizationUsesOpenFGA := sync.OnceValues(func() (bool, error) {
		return s.organizationUsesOpenFGA(ctx, rctx)
	})
	validUser := func(user string) bool {
		if strings.TrimSpace(user) == "" {
			errs = append(errs, "role assignment user is required")
			return false
		}
		if _, err := pmauthorization.OpenFGAUser(user); err != nil {
			openFGA, lookupErr := organizationUsesOpenFGA()
			if lookupErr != nil {
				errs = append(errs, fmt.Sprintf("cannot determine authorization backend for role assignment: %v", lookupErr))
				return false
			}
			if openFGA {
				errs = append(errs, fmt.Sprintf("cannot assign a role to %q: %v", sanitizeUserID(user), err))
				return false
			}
		}
		return true
	}
	for _, inv := range invites {
		if strings.TrimSpace(inv.Email) == "" {
			errs = append(errs, "invite email is required")
			continue
		}
		if len(inv.Roles) > 0 && !validUser(inv.Email) {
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
		if len(change.Roles) == 0 || !validUser(change.UserID) {
			continue
		}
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
	available, err := s.availableRoles(rctx)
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
