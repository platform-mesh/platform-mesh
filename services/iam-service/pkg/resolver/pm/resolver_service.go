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

package pm

import (
	"context"
	"errors"
	"slices"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	pmcontext "go.platform-mesh.io/golang-commons/context"
	"go.platform-mesh.io/iam-service/pkg/config"
	"go.platform-mesh.io/iam-service/pkg/fga"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/idm"
	"go.platform-mesh.io/iam-service/pkg/pager"
	"go.platform-mesh.io/iam-service/pkg/resolver/api"
	serrors "go.platform-mesh.io/iam-service/pkg/resolver/errors"
	"go.platform-mesh.io/iam-service/pkg/resolver/transformer"
	"go.platform-mesh.io/iam-service/pkg/roleassignments"
	"go.platform-mesh.io/iam-service/pkg/roles"
	"go.platform-mesh.io/iam-service/pkg/sorter"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
)

var _ api.ResolverService = (*Service)(nil)
var _ UserRolesResolver = (*fga.Service)(nil)

const ownerRoleID = "owner"

// UserRolesResolver returns the roles the authenticated user holds for a resource.
// It hides the authorization backend, so another implementation can replace OpenFGA.
type UserRolesResolver interface {
	GetMyRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error)
}

type roleService interface {
	ListUsersWithRoleCounts(context.Context, graph.ResourceContext, []string, []string) (*fga.UsersWithRoleCounts, error)
	AssignRolesToUsers(context.Context, graph.ResourceContext, []*graph.UserRoleChange, []*graph.InviteInput) (*graph.RoleAssignmentResult, error)
	RemoveRole(context.Context, graph.ResourceContext, graph.RemoveRoleInput) (*graph.RoleRemovalResult, error)
	GetRoles(context.Context, graph.ResourceContext) ([]*graph.Role, error)
}

// bindingRoles derives the user list and role totals from role bindings.
type bindingRoles struct{ *roleassignments.Service }

func (b bindingRoles) ListUsersWithRoleCounts(ctx context.Context, rctx graph.ResourceContext, roleFilters, countRoleFilters []string) (*fga.UsersWithRoleCounts, error) {
	users, err := b.ListUsers(ctx, rctx, roleFilters)
	if err != nil {
		return nil, err
	}
	definitions, err := b.GetRoles(ctx, rctx)
	if err != nil {
		return nil, err
	}
	result := &fga.UsersWithRoleCounts{Users: users}
	for _, role := range definitions {
		if !slices.Contains(countRoleFilters, role.ID) {
			continue
		}
		count, err := b.CountUsersForRole(ctx, rctx, role.ID)
		if err != nil {
			return nil, err
		}
		result.RoleCounts = append(result.RoleCounts, &graph.RoleCount{Role: role, Count: count})
	}
	return result, nil
}

type Service struct {
	fgaService    roleService
	userRoles     UserRolesResolver
	userDirectory idm.UserDirectory
	userSorter    sorter.UserSorter
	pager         pager.Pager
	mgr           mcmanager.Manager
	transformer   *transformer.UserTransformer
}

func (s *Service) Me(ctx context.Context) (*graph.User, error) {
	webToken, err := pmcontext.GetWebTokenFromContext(ctx)
	if err != nil {
		return nil, serrors.ErrInternal
	}

	u := &graph.User{
		UserID:    webToken.Subject,
		Email:     webToken.Mail,
		FirstName: &webToken.FirstName,
		LastName:  &webToken.LastName,
	}

	return s.transformer.Transform(u), nil
}

func (s *Service) User(ctx context.Context, userID string) (*graph.User, error) {
	user, err := s.userDirectory.UserByMail(ctx, userID)
	if err != nil {
		return nil, err
	}

	return s.transformer.Transform(user), nil
}

func (s *Service) Users(ctx context.Context, rctx graph.ResourceContext, roleFilters, countRoleFilters []string, sortBy *graph.SortByInput, page *graph.PageInput) (*graph.UserConnection, error) {
	rolesToCount := append([]string{}, countRoleFilters...)
	if !slices.Contains(rolesToCount, ownerRoleID) {
		rolesToCount = append(rolesToCount, ownerRoleID)
	}

	result, err := s.fgaService.ListUsersWithRoleCounts(ctx, rctx, roleFilters, rolesToCount)
	if err != nil {
		return nil, err
	}
	allUserRoles := result.Users

	ownersCount := 0
	roleCounts := make([]*graph.RoleCount, 0, len(countRoleFilters))
	for _, roleCount := range result.RoleCounts {
		if roleCount.Role.ID == ownerRoleID {
			ownersCount = roleCount.Count
		}
		if slices.Contains(countRoleFilters, roleCount.Role.ID) {
			roleCounts = append(roleCounts, roleCount)
		}
	}

	err = s.userDirectory.EnrichUserRoles(ctx, allUserRoles)
	if err != nil {
		return nil, err
	}

	s.userSorter.SortUserRoles(allUserRoles, sortBy)

	for _, ur := range allUserRoles {
		ur.User = s.transformer.Transform(ur.User)
	}

	totalCount := len(allUserRoles)
	paginatedUserRoles, pageInfo := s.pager.PaginateUserRoles(allUserRoles, page, totalCount)

	return &graph.UserConnection{
		Users:       paginatedUserRoles,
		PageInfo:    pageInfo,
		OwnersCount: ownersCount,
		RoleCounts:  roleCounts,
	}, nil
}

func (s *Service) KnownUsers(ctx context.Context, sortBy *graph.SortByInput, page *graph.PageInput) (*graph.UserConnection, error) {
	// Fetch all known users from the identity provider
	users, err := s.userDirectory.GetUsers(ctx)
	if err != nil {
		return nil, err
	}

	// Sort users using the new SortUsers method
	s.userSorter.SortUsers(users, sortBy)

	// Paginate users using the new PaginateUsers method
	totalCount := len(users)
	paginatedUsers, pageInfo := s.pager.PaginateUsers(users, page, totalCount)

	// Convert []*graph.User to []*graph.UserRoles for GraphQL compatibility
	// For known users without role context, we create UserRoles with empty roles
	userRoles := make([]*graph.UserRoles, len(paginatedUsers))
	for i, user := range paginatedUsers {
		userRoles[i] = &graph.UserRoles{
			User:  s.transformer.Transform(user),
			Roles: []*graph.Role{}, // Empty roles for known users query
		}
	}

	return &graph.UserConnection{
		Users:       userRoles,
		PageInfo:    pageInfo,
		OwnersCount: 0,
		RoleCounts:  []*graph.RoleCount{},
	}, nil
}

func (s *Service) AssignRolesToUsers(ctx context.Context, rCtx graph.ResourceContext, changes []*graph.UserRoleChange, invites []*graph.InviteInput) (*graph.RoleAssignmentResult, error) {
	return s.fgaService.AssignRolesToUsers(ctx, rCtx, changes, invites)
}

func (s *Service) RemoveRole(ctx context.Context, rCtx graph.ResourceContext, input graph.RemoveRoleInput) (*graph.RoleRemovalResult, error) {
	return s.fgaService.RemoveRole(ctx, rCtx, input)
}

func (s *Service) Roles(ctx context.Context, context graph.ResourceContext) ([]*graph.Role, error) {
	return s.fgaService.GetRoles(ctx, context)
}

func (s *Service) MyRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error) {
	if s.userRoles == nil {
		return nil, errors.New("myRoles is not available with role bindings")
	}
	return s.userRoles.GetMyRoles(ctx, rctx)
}

func NewResolverService(fgaClient openfgav1.OpenFGAServiceClient, userDirectory idm.UserDirectory, cfg *config.ServiceConfig, mgr mcmanager.Manager, rolesRetriever roles.RolesRetriever) *Service {
	wsClientFactory := workspace.NewClientFactory(mgr)
	fgaService := fga.New(fgaClient, cfg, wsClientFactory, userDirectory, rolesRetriever)
	return newResolver(fgaService, fgaService, userDirectory, cfg, mgr)
}

func NewResolverServiceWithBindings(userDirectory idm.UserDirectory, cfg *config.ServiceConfig, mgr mcmanager.Manager, rolesRetriever roles.RolesRetriever, assignments, invites workspace.ClientFactory) *Service {
	access := roleassignments.NewWithInviteClients(assignments, invites, userDirectory, rolesRetriever)
	return newResolver(bindingRoles{access}, nil, userDirectory, cfg, mgr)
}

func newResolver(fgaService roleService, userRoles UserRolesResolver, userDirectory idm.UserDirectory, cfg *config.ServiceConfig, mgr mcmanager.Manager) *Service {
	return &Service{
		fgaService:    fgaService,
		userRoles:     userRoles,
		userDirectory: userDirectory,
		userSorter:    sorter.NewUserSorterWithConfig(cfg),
		pager:         pager.NewPager(cfg),
		mgr:           mgr,
		transformer:   transformer.NewUserTransformer(&cfg.JWT),
	}
}
