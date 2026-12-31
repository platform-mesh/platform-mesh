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

package fga

import (
	"context"
	"fmt"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"go.opentelemetry.io/otel"
	"google.golang.org/grpc/status"

	pmcontext "go.platform-mesh.io/golang-commons/context"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/fga/util"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/config"
	appcontext "go.platform-mesh.io/iam-service/pkg/context"
	"go.platform-mesh.io/iam-service/pkg/fga/store"
	"go.platform-mesh.io/iam-service/pkg/fga/tuples"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/resolver/transformer"
	"go.platform-mesh.io/iam-service/pkg/roles"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	"k8s.io/apimachinery/pkg/util/sets"
)

var (
	userFilter = []*openfgav1.UserTypeFilter{{Type: "user"}}
)

// sanitizeUserID returns a sanitized version of the userID for logging (first 3 chars + ***)
// to avoid logging PII information
func sanitizeUserID(userID string) string {
	if len(userID) <= 3 {
		return userID
	}
	return userID[:3] + "***"
}

type UserIDToRoles map[string][]string

// IDMUserChecker checks if a user exists in the Identity Management system
type IDMUserChecker interface {
	UserByMail(ctx context.Context, userID string) (*graph.User, error)
}

type Service struct {
	client          openfgav1.OpenFGAServiceClient
	helper          store.StoreHelper
	rolesRetriever  roles.RolesRetriever
	wsClientFactory workspace.ClientFactory
	idmChecker      IDMUserChecker
	transformer     *transformer.UserTransformer
}

func New(client openfgav1.OpenFGAServiceClient, cfg *config.ServiceConfig, wsClientFactory workspace.ClientFactory, idmChecker IDMUserChecker, rolesRetriever roles.RolesRetriever) *Service {
	var jwtCfg *config.JWTConfig
	storeTTL := config.NewServiceConfig().OpenFGA.StoreCacheTTL
	if cfg != nil {
		jwtCfg = &cfg.JWT
		storeTTL = cfg.OpenFGA.StoreCacheTTL
	}
	return &Service{
		client:          client,
		helper:          store.NewFGAStoreHelper(storeTTL),
		rolesRetriever:  rolesRetriever,
		wsClientFactory: wsClientFactory,
		idmChecker:      idmChecker,
		transformer:     transformer.NewUserTransformer(jwtCfg),
	}
}

// UsersWithRoleCounts holds the users of a resource and the user totals of the counted roles.
type UsersWithRoleCounts struct {
	Users      []*graph.UserRoles
	RoleCounts []*graph.RoleCount
}

// ListUsersWithRoleCounts returns the users holding any of roleFilters on the resource, or any role when
// roleFilters is empty. It also counts the users of each role in countRoleFilters, independent of
// roleFilters; an empty countRoleFilters returns no counts. Roles not defined for the resource are ignored.
func (s *Service) ListUsersWithRoleCounts(ctx context.Context, rctx graph.ResourceContext, roleFilters, countRoleFilters []string) (*UsersWithRoleCounts, error) {
	log := logger.LoadLoggerFromContext(ctx)
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "fga.ListUsersWithRoleCounts")
	defer span.End()

	kctx, err := appcontext.GetKCPContext(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get kcp user context")
	}

	storeID, err := s.helper.GetStoreID(ctx, s.client, kctx.OrganizationName)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get store ID for organization %s", kctx.OrganizationName)
	}

	roleDefinitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get available roles for group resource %s/%s", rctx.Group, rctx.Kind)
	}
	availableRoles := roles.GetAvailableRoleIDs(roleDefinitions)
	appliedRoles := filterAvailableRoles(roleFilters, availableRoles, log)

	var appliedCountRoles []string
	if len(countRoleFilters) > 0 {
		appliedCountRoles = filterAvailableRoles(countRoleFilters, availableRoles, log)
	}

	userRoles := sets.New(appliedRoles...)
	rolesToList := userRoles.Union(sets.New(appliedCountRoles...)).UnsortedList()
	if len(rolesToList) == 0 {
		return &UsersWithRoleCounts{Users: []*graph.UserRoles{}, RoleCounts: []*graph.RoleCount{}}, nil
	}

	users, counts, err := s.listUsersParallel(ctx, rctx, storeID, rolesToList, userRoles, roleDefinitions)
	if err != nil {
		return nil, err
	}

	countRoles := sets.New(appliedCountRoles...)
	roleCounts := make([]*graph.RoleCount, 0, len(appliedCountRoles))
	for _, roleDef := range roleDefinitions {
		if !countRoles.Has(roleDef.ID) {
			continue
		}
		roleCounts = append(roleCounts, &graph.RoleCount{
			Role: &graph.Role{
				ID:          roleDef.ID,
				DisplayName: roleDef.DisplayName,
				Description: roleDef.Description,
			},
			Count: counts[roleDef.ID],
		})
	}

	return &UsersWithRoleCounts{Users: users, RoleCounts: roleCounts}, nil
}

// listUsersParallel performs parallel ListUsers calls for multiple roles
func (s *Service) listUsersParallel(ctx context.Context, rctx graph.ResourceContext, storeID string, roles []string, rolesForUsers sets.Set[string], roleDefinitions []roles.RoleDefinition) ([]*graph.UserRoles, map[string]int, error) {
	type roleResult struct {
		role  string
		users *openfgav1.ListUsersResponse
		err   error
	}
	fgaTypeName := util.ConvertToTypeName(rctx.Group, rctx.Kind)

	// Create channels for goroutine communication
	resultChan := make(chan roleResult, len(roles))

	clusterId, err := appcontext.GetClusterId(ctx)
	if err != nil {
		return nil, nil, errors.Wrap(err, "failed to get cluster ID from context")
	}

	// Launch goroutines for each role
	for _, role := range roles {
		go func(role string) {
			req := &openfgav1.ListUsersRequest{
				StoreId: storeID,
				Object: &openfgav1.Object{
					Type: "role",
					Id: fmt.Sprintf("%s/%s/%s/%s",
						fgaTypeName,
						clusterId,
						rctx.Resource.Name,
						role),
				},
				Relation:    "assignee",
				UserFilters: userFilter,
			}

			users, err := s.client.ListUsers(ctx, req)
			resultChan <- roleResult{
				role:  role,
				users: users,
				err:   err,
			}
		}(role)
	}

	// Collect results from all goroutines
	allUserIDToRoles := UserIDToRoles{}
	roleCounts := make(map[string]int, len(roles))

	for range roles {
		result := <-resultChan

		// Handle any errors
		if result.err != nil {
			return nil, nil, errors.Wrap(result.err, "failed to list users for resource %s with role %s", rctx.Resource.Name, result.role)
		}

		roleUserIDs := sets.New[string]()
		for _, tuple := range result.users.Users {
			user := tuple.User.(*openfgav1.User_Object)
			userID := util.DecodeUserID(user.Object.Id)
			roleUserIDs.Insert(userID)
			if rolesForUsers.Has(result.role) {
				allUserIDToRoles[userID] = append(allUserIDToRoles[userID], result.role)
			}
		}
		roleCounts[result.role] = roleUserIDs.Len()
	}

	// Convert UserIDToRoles to []*graph.UserRoles
	return convertToGraphUserRoles(roleDefinitions, allUserIDToRoles), roleCounts, nil
}

// convertToGraphUserRoles converts UserIDToRoles map to []*graph.UserRoles
func convertToGraphUserRoles(roleDefinitions []roles.RoleDefinition, userIDToRoles UserIDToRoles) []*graph.UserRoles {
	result := make([]*graph.UserRoles, 0, len(userIDToRoles))

	// Create a map for quick role definition lookup
	roleDefMap := make(map[string]roles.RoleDefinition)
	for _, roleDef := range roleDefinitions {
		roleDefMap[roleDef.ID] = roleDef
	}

	for userID, roleNames := range userIDToRoles {
		// Create User with available information (only userID from OpenFGA)
		user := &graph.User{
			UserID: "",
			Email:  userID, // Not available from OpenFGA ListUsers response
		}

		// Convert role names to Role objects
		var rArr []*graph.Role
		for _, roleName := range roleNames {
			if roleDef, exists := roleDefMap[roleName]; exists {
				role := &graph.Role{
					ID:          roleDef.ID,
					DisplayName: roleDef.DisplayName,
					Description: roleDef.Description,
				}
				rArr = append(rArr, role)
			}
		}

		userRoles := &graph.UserRoles{
			User:  user,
			Roles: rArr,
		}

		result = append(result, userRoles)
	}

	return result
}

func (s *Service) GetRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error) {
	log := logger.LoadLoggerFromContext(ctx)
	log = log.MustChildLoggerWithAttributes("group", rctx.Group, "kind", rctx.Kind)
	_, span := otel.GetTracerProvider().Tracer("").Start(ctx, "fga.GetRoles")
	defer span.End()

	// Get role definitions from the rArr retriever
	roleDefinitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get role definitions for group resource %s/%s", rctx.Group, rctx.Kind)
	}

	// Convert to graph.Role objects
	var rArr []*graph.Role
	for _, roleDef := range roleDefinitions {
		role := &graph.Role{
			ID:          roleDef.ID,
			DisplayName: roleDef.DisplayName,
			Description: roleDef.Description,
		}
		rArr = append(rArr, role)
	}

	log.Debug().Int("roleCount", len(rArr)).Msg("Successfully retrieved rArr")
	return rArr, nil
}

// GetMyRoles returns the roles the authenticated user holds for the given resource, including roles inherited from parent resources
func (s *Service) GetMyRoles(ctx context.Context, rctx graph.ResourceContext) ([]*graph.Role, error) {
	log := logger.LoadLoggerFromContext(ctx)
	log = log.MustChildLoggerWithAttributes("group", rctx.Group, "kind", rctx.Kind)
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "fga.GetMyRoles")
	defer span.End()

	webToken, err := pmcontext.GetWebTokenFromContext(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get web token from context")
	}

	kctx, err := appcontext.GetKCPContext(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get kcp user context")
	}

	storeID, err := s.helper.GetStoreID(ctx, s.client, kctx.OrganizationName)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get store ID for organization %s", kctx.OrganizationName)
	}

	clusterId, err := appcontext.GetClusterId(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get cluster ID from context")
	}

	ai, err := appcontext.GetAccountInfo(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get account info from context")
	}

	availableRoles, err := s.GetRoles(ctx, rctx)
	if err != nil {
		return nil, err
	}
	if len(availableRoles) == 0 {
		return []*graph.Role{}, nil
	}

	fgaTypeName := util.ConvertToTypeName(rctx.Group, rctx.Kind)
	object := tuples.ResourceObject(fgaTypeName, clusterId, rctx.Resource)
	user := fmt.Sprintf("user:%s", webToken.Mail)
	contextualTuples := tuples.GenerateContextualTuples(&rctx, ai)

	checks := make([]*openfgav1.BatchCheckItem, 0, len(availableRoles))
	for _, role := range availableRoles {
		item := &openfgav1.BatchCheckItem{
			CorrelationId: role.ID,
			TupleKey: &openfgav1.CheckRequestTupleKey{
				Object:   object,
				Relation: role.ID,
				User:     user,
			},
		}
		if len(contextualTuples.TupleKeys) > 0 {
			item.ContextualTuples = contextualTuples
		}
		checks = append(checks, item)
	}

	resp, err := s.client.BatchCheck(ctx, &openfgav1.BatchCheckRequest{StoreId: storeID, Checks: checks})
	if err != nil {
		return nil, errors.Wrap(err, "failed to batch check roles for object %s", object)
	}

	myRoles := []*graph.Role{}
	for _, role := range availableRoles {
		result, ok := resp.GetResult()[role.ID]
		if !ok {
			return nil, errors.New("missing batch check result for role %s", role.ID)
		}
		if result.GetError() != nil {
			return nil, errors.New("batch check failed for role %s: %s", role.ID, result.GetError().GetMessage())
		}
		if result.GetAllowed() {
			myRoles = append(myRoles, role)
		}
	}

	log.Debug().Int("roleCount", len(myRoles)).Msg("Successfully retrieved user roles")
	return myRoles, nil
}

func filterAvailableRoles(roleFilters, availableRoles []string, log *logger.Logger) []string {
	var appliedRoles []string
	if len(roleFilters) > 0 {
		log.Debug().Interface("roleFilters", roleFilters).Interface("availableRoles", availableRoles).Msg("Applying role filters")
		for _, role := range availableRoles {
			if contains := containsString(roleFilters, role); contains {
				appliedRoles = append(appliedRoles, role)
			}
		}
	} else {
		appliedRoles = availableRoles
	}
	return appliedRoles
}

// AssignRolesToUsers creates tuples in FGA for the given users and roles, and processes invites
func (s *Service) AssignRolesToUsers(ctx context.Context, rctx graph.ResourceContext, changes []*graph.UserRoleChange, invites []*graph.InviteInput) (*graph.RoleAssignmentResult, error) {
	log := logger.LoadLoggerFromContext(ctx)
	log = log.MustChildLoggerWithAttributes("group", rctx.Group, "kind", rctx.Kind)
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "fga.AssignRolesToUsers")
	defer span.End()

	clusterId, err := appcontext.GetClusterId(ctx)
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get cluster ID from account path")
	}

	kctx, err := appcontext.GetKCPContext(ctx)
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get kcp user context")
	}
	fgaTypeName := util.ConvertToTypeName(rctx.Group, rctx.Kind)

	storeID, err := s.helper.GetStoreID(ctx, s.client, kctx.OrganizationName)
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get store ID for organization %s", kctx.OrganizationName)
	}

	var allErrors []string
	var totalAssigned int

	// Process invites first - create Invite resources for users that don't exist
	// and then assign their roles
	if len(invites) > 0 {
		invitedCount, inviteErrors := s.processInvites(ctx, rctx, invites, storeID, fgaTypeName, clusterId, log)
		totalAssigned += invitedCount
		allErrors = append(allErrors, inviteErrors...)
	}

	// Process regular user role changes (for existing users)
	for _, change := range changes {
		changeLog := log.MustChildLoggerWithAttributes("userId", sanitizeUserID(change.UserID))
		changeLog.Debug().Interface("roles", change.Roles).Msg("Processing role assignment")

		// Validate that only available roles are being assigned
		roleDefinitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
		if err != nil { // coverage-ignore
			errMsg := fmt.Sprintf("failed to get role definitions for group resource '%s/%s': %v", rctx.Group, rctx.Kind, err)
			allErrors = append(allErrors, errMsg)
			log.Error().Err(err).Msg("Failed to retrieve role definitions")
			continue
		}
		availableRoles := roles.GetAvailableRoleIDs(roleDefinitions)

		for _, role := range change.Roles {
			roleLog := changeLog.MustChildLoggerWithAttributes("role", role)
			if !containsString(availableRoles, role) {
				errMsg := fmt.Sprintf("role '%s' is not allowed for user '%s'. Only roles %v are permitted", role, sanitizeUserID(change.UserID), availableRoles)
				allErrors = append(allErrors, errMsg)
				roleLog.Warn().Interface("availableRoles", availableRoles).Msg("Invalid role assignment attempted")
				continue
			}

			// Assign the role to the user
			count, errs := s.assignRoleToUser(ctx, change.UserID, role, rctx, storeID, fgaTypeName, clusterId, roleLog)
			totalAssigned += count
			allErrors = append(allErrors, errs...)
		}
	}

	// Determine overall success
	success := len(allErrors) == 0

	return &graph.RoleAssignmentResult{
		Success:       success,
		Errors:        allErrors,
		AssignedCount: totalAssigned,
	}, nil
}

// RemoveRole removes a role from a user by deleting the tuple in FGA
func (s *Service) RemoveRole(ctx context.Context, rctx graph.ResourceContext, input graph.RemoveRoleInput) (*graph.RoleRemovalResult, error) {
	log := logger.LoadLoggerFromContext(ctx)
	log = log.MustChildLoggerWithAttributes("group", rctx.Group, "kind", rctx.Kind)
	ctx, span := otel.GetTracerProvider().Tracer("").Start(ctx, "fga.RemoveRole")
	defer span.End()

	clusterId, err := appcontext.GetClusterId(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get cluster ID from account path")
	}

	fgaTypeName := util.ConvertToTypeName(rctx.Group, rctx.Kind)
	kctx, err := appcontext.GetKCPContext(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get kcp user context")
	}

	storeID, err := s.helper.GetStoreID(ctx, s.client, kctx.OrganizationName)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get store ID for organization %s", kctx.OrganizationName)
	}

	log.Debug().Str("userId", sanitizeUserID(input.UserID)).Str("role", input.Role).Msg("Processing role removal")

	// Validate that only available roles can be removed
	roleDefinitions, err := s.rolesRetriever.GetRoleDefinitions(rctx)
	if err != nil {
		errMsg := fmt.Sprintf("failed to get role definitions for group resource '%s/%s': %v", rctx.Group, rctx.Kind, err)
		log.Error().Err(err).Msg("Failed to retrieve role definitions")
		return &graph.RoleRemovalResult{
			Success:     false,
			Error:       &errMsg,
			WasAssigned: false,
		}, nil
	}
	availableRoles := roles.GetAvailableRoleIDs(roleDefinitions)

	if !containsString(availableRoles, input.Role) {
		errMsg := fmt.Sprintf("role '%s' is not allowed. Only roles %v are permitted", input.Role, availableRoles)
		log.Warn().Str("role", input.Role).Str("userId", sanitizeUserID(input.UserID)).Interface("availableRoles", availableRoles).Msg("Invalid role removal attempted")
		return &graph.RoleRemovalResult{
			Success:     false,
			Error:       &errMsg,
			WasAssigned: false,
		}, nil
	}

	// First, check if the tuple exists by trying to read it
	readTuple := &openfgav1.ReadRequestTupleKey{
		User:     util.FormatUser(input.UserID),
		Relation: "assignee",
		Object: fmt.Sprintf("role:%s/%s/%s/%s",
			fgaTypeName,
			clusterId,
			rctx.Resource.Name,
			input.Role),
	}

	readReq := &openfgav1.ReadRequest{
		StoreId:  storeID,
		TupleKey: readTuple,
	}

	readResp, err := s.client.Read(ctx, readReq)
	if err != nil {
		log.Error().Err(err).Str("role", input.Role).Str("userId", sanitizeUserID(input.UserID)).Msg("Failed to check if tuple exists")
		errMsg := fmt.Sprintf("failed to check role assignment: %v", err)
		return &graph.RoleRemovalResult{
			Success:     false,
			Error:       &errMsg,
			WasAssigned: false,
		}, nil
	}

	// Check if the tuple was found
	wasAssigned := len(readResp.Tuples) > 0
	if !wasAssigned {
		log.Info().Str("role", input.Role).Str("userId", sanitizeUserID(input.UserID)).Msg("Role was not assigned to user - nothing to remove")
		return &graph.RoleRemovalResult{
			Success:     true,
			Error:       nil,
			WasAssigned: false,
		}, nil
	}

	// Delete the tuple from FGA
	deleteTuple := &openfgav1.TupleKeyWithoutCondition{
		User:     util.FormatUser(input.UserID),
		Relation: "assignee",
		Object: fmt.Sprintf("role:%s/%s/%s/%s",
			fgaTypeName,
			clusterId,
			rctx.Resource.Name,
			input.Role),
	}

	deleteReq := &openfgav1.WriteRequest{
		StoreId: storeID,
		Deletes: &openfgav1.WriteRequestDeletes{
			TupleKeys: []*openfgav1.TupleKeyWithoutCondition{deleteTuple},
		},
	}

	_, err = s.client.Write(ctx, deleteReq)
	if err != nil {
		log.Error().Err(err).Str("role", input.Role).Str("userId", sanitizeUserID(input.UserID)).Msg("Failed to delete tuple from FGA")
		errMsg := fmt.Sprintf("failed to remove role '%s' from user '%s': %v", input.Role, sanitizeUserID(input.UserID), err)
		return &graph.RoleRemovalResult{
			Success:     false,
			Error:       &errMsg,
			WasAssigned: true,
		}, nil
	}

	log.Info().Str("role", input.Role).Str("userId", sanitizeUserID(input.UserID)).Msg("Successfully removed role from user")
	return &graph.RoleRemovalResult{
		Success:     true,
		Error:       nil,
		WasAssigned: true,
	}, nil
}

var containsString = func(arr []string, s string) bool {
	for _, a := range arr {
		if a == s {
			return true
		}
	}
	return false
}

func isDuplicateWriteError(err error) bool {
	if err == nil {
		return false
	}

	s, ok := status.FromError(err)
	return ok && int32(s.Code()) == int32(openfgav1.ErrorCode_write_failed_due_to_invalid_input)
}
