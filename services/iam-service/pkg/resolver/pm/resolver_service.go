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

const ownerRoleID = "owner"

// AccessBackend stores role assignments. The fga backend writes OpenFGA
// tuples directly; the role assignment backend writes labelled ClusterRoleBindings, which the
// authorization controller projects into RBAC or OpenFGA.
type AccessBackend interface {
	GetRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error)
	ListUsers(ctx context.Context, rctx graph.ResourceContext, roleFilters []string) ([]*graph.UserRoles, error)
	CountUsersForRole(ctx context.Context, rctx graph.ResourceContext, roleID string) (int, error)
	AssignRolesToUsers(ctx context.Context, rctx graph.ResourceContext, changes []*graph.UserRoleChange, invites []*graph.InviteInput) (*graph.RoleAssignmentResult, error)
	RemoveRole(ctx context.Context, rctx graph.ResourceContext, input graph.RemoveRoleInput) (*graph.RoleRemovalResult, error)
}

var (
	_ AccessBackend = (*fga.Service)(nil)
	_ AccessBackend = (*roleassignments.Service)(nil)
)

type Service struct {
	access        AccessBackend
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

func (s *Service) Users(ctx context.Context, rctx graph.ResourceContext, roleFilters []string, sortBy *graph.SortByInput, page *graph.PageInput) (*graph.UserConnection, error) {
	ownersCount, err := s.access.CountUsersForRole(ctx, rctx, ownerRoleID)
	if err != nil {
		return nil, err
	}

	allUserRoles, err := s.access.ListUsers(ctx, rctx, roleFilters)
	if err != nil {
		return nil, err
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
	}, nil
}

func (s *Service) AssignRolesToUsers(ctx context.Context, rCtx graph.ResourceContext, changes []*graph.UserRoleChange, invites []*graph.InviteInput) (*graph.RoleAssignmentResult, error) {
	return s.access.AssignRolesToUsers(ctx, rCtx, changes, invites)
}

func (s *Service) RemoveRole(ctx context.Context, rCtx graph.ResourceContext, input graph.RemoveRoleInput) (*graph.RoleRemovalResult, error) {
	return s.access.RemoveRole(ctx, rCtx, input)
}

func (s *Service) Roles(ctx context.Context, context graph.ResourceContext) ([]*graph.Role, error) {
	return s.access.GetRoles(ctx, context)
}

func NewResolverService(fgaClient openfgav1.OpenFGAServiceClient, userDirectory idm.UserDirectory, cfg *config.ServiceConfig, mgr mcmanager.Manager, rolesRetriever roles.RolesRetriever) *Service {
	clients := workspace.NewClientFactory(mgr)
	return NewResolverServiceWithClients(fgaClient, userDirectory, cfg, mgr, rolesRetriever, clients, clients)
}

func NewResolverServiceWithClients(fgaClient openfgav1.OpenFGAServiceClient, userDirectory idm.UserDirectory, cfg *config.ServiceConfig, mgr mcmanager.Manager, rolesRetriever roles.RolesRetriever, assignmentClients, inviteClients workspace.ClientFactory) *Service {
	wsClientFactory := workspace.NewClientFactory(mgr)
	var access AccessBackend
	if cfg.AccessBackend == config.AccessBackendRoleAssignments {
		access = roleassignments.NewWithInviteClients(assignmentClients, inviteClients, userDirectory, rolesRetriever)
	} else {
		access = fga.New(fgaClient, cfg, wsClientFactory, userDirectory, rolesRetriever)
	}

	return &Service{
		access:        access,
		userDirectory: userDirectory,
		userSorter:    sorter.NewUserSorterWithConfig(cfg),
		pager:         pager.NewPager(cfg),
		mgr:           mgr,
		transformer:   transformer.NewUserTransformer(&cfg.JWT),
	}
}
