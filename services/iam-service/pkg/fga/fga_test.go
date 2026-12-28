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
	"path/filepath"
	"sort"
	"testing"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/golang-commons/jwt"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/config"
	appcontext "go.platform-mesh.io/iam-service/pkg/context"
	fgamocks "go.platform-mesh.io/iam-service/pkg/fga/mocks"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/roles"

	"k8s.io/utils/ptr"
)

type countingRolesRetriever struct {
	delegate roles.RolesRetriever
	calls    int
}

func (r *countingRolesRetriever) GetRoleDefinitions(resourceContext graph.ResourceContext) ([]roles.RoleDefinition, error) {
	r.calls++
	return r.delegate.GetRoleDefinitions(resourceContext)
}

// createTestConfig creates a test configuration
func createTestConfig() *config.ServiceConfig {
	testRolesFile := filepath.Join("testdata", "roles.yaml")
	return &config.ServiceConfig{
		OpenFGA: config.OpenFGAConfig{
			GRPCAddr:      "localhost:8081",
			StoreCacheTTL: 5 * time.Minute,
		},
		Roles: config.RolesConfig{
			FilePath: testRolesFile,
		},
		Keycloak: config.KeycloakConfig{
			Cache: config.KeycloakCacheConfig{
				TTL:     5 * time.Minute,
				Enabled: true,
			},
		},
	}
}

// createTestService creates a test service with a real roles retriever
func createTestService(t *testing.T) (*Service, *fgamocks.OpenFGAServiceClient) {
	client := fgamocks.NewOpenFGAServiceClient(t)

	// Use real roles retriever with test data
	testRolesFile := filepath.Join("testdata", "roles.yaml")
	rolesRetriever, err := roles.NewFileBasedRolesRetriever(testRolesFile)
	if err != nil {
		t.Fatalf("Failed to create roles retriever: %v", err)
	}

	// Create config with proper OpenFGA settings
	cfg := createTestConfig()
	service := New(client, cfg, nil, nil, rolesRetriever)
	return service, client
}

func TestNew(t *testing.T) {
	client := fgamocks.NewOpenFGAServiceClient(t)

	// Use real roles retriever with test data
	testRolesFile := filepath.Join("testdata", "roles.yaml")
	rolesRetriever, err := roles.NewFileBasedRolesRetriever(testRolesFile)
	assert.NoError(t, err)

	// Create config with testdata roles file
	cfg := createTestConfig()
	service := New(client, cfg, nil, nil, rolesRetriever)

	assert.NotNil(t, service)
}

func TestService_ListUsers_Success(t *testing.T) {
	service, client := createTestService(t)

	ctx := context.Background()
	ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	})

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	ai := &pmcorev1alpha1.AccountInfo{
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account: pmcorev1alpha1.AccountLocation{
				GeneratedClusterId: "cluster-123",
			},
		},
	}

	roleFilters := []string{"owner", "member"}
	storeID := "store-123"

	// Mock ListStores call for StoreHelper
	listStoresResponse := &openfgav1.ListStoresResponse{
		Stores: []*openfgav1.Store{
			{
				Id:   storeID,
				Name: "test-org",
			},
		},
	}
	client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(listStoresResponse, nil)

	// Mock ListUsers calls for each role
	ownerUsersResponse := &openfgav1.ListUsersResponse{
		Users: []*openfgav1.User{
			{
				User: &openfgav1.User_Object{
					Object: &openfgav1.Object{
						Type: "user",
						Id:   "user1",
					},
				},
			},
			{
				User: &openfgav1.User_Object{
					Object: &openfgav1.Object{
						Type: "user",
						Id:   "user2",
					},
				},
			},
		},
	}

	memberUsersResponse := &openfgav1.ListUsersResponse{
		Users: []*openfgav1.User{
			{
				User: &openfgav1.User_Object{
					Object: &openfgav1.Object{
						Type: "user",
						Id:   "user2",
					},
				},
			},
			{
				User: &openfgav1.User_Object{
					Object: &openfgav1.Object{
						Type: "user",
						Id:   "user3",
					},
				},
			},
		},
	}

	// Expect calls for owner and member roles
	client.EXPECT().ListUsers(mock.Anything, mock.MatchedBy(func(req *openfgav1.ListUsersRequest) bool {
		return req.StoreId == storeID &&
			req.Object.Type == "role" &&
			req.Object.Id == "core_platform-mesh_io_account/cluster-123/test-account/owner" &&
			req.Relation == "assignee"
	})).Return(ownerUsersResponse, nil)

	client.EXPECT().ListUsers(mock.Anything, mock.MatchedBy(func(req *openfgav1.ListUsersRequest) bool {
		return req.StoreId == storeID &&
			req.Object.Type == "role" &&
			req.Object.Id == "core_platform-mesh_io_account/cluster-123/test-account/member" &&
			req.Relation == "assignee"
	})).Return(memberUsersResponse, nil)

	// Set cluster ID in context since it's now retrieved from context instead of accountinfo
	ctx = appcontext.SetClusterId(ctx, ai.Spec.Account.GeneratedClusterId)

	result, err := service.ListUsersWithRoleCounts(ctx, rCtx, roleFilters, nil)

	assert.NoError(t, err)
	assert.NotNil(t, result)

	// Verify the results - convert to map for easier testing
	resultMap := make(map[string][]string)
	for _, userRoles := range result.Users {
		var roleNames []string
		for _, role := range userRoles.Roles {
			roleNames = append(roleNames, role.ID)
		}
		sort.Strings(roleNames) // Sort for deterministic comparison
		resultMap[userRoles.User.Email] = roleNames
	}

	expected := map[string][]string{
		"user1": {"owner"},
		"user2": {"member", "owner"}, // sorted alphabetically
		"user3": {"member"},
	}

	assert.Equal(t, expected, resultMap)
}

func TestService_ListUsersWithRoleCounts_ReusesRoleLookups(t *testing.T) {
	service, client := createTestService(t)
	rolesRetriever := &countingRolesRetriever{delegate: service.rolesRetriever}
	service.rolesRetriever = rolesRetriever

	ctx := appcontext.SetKCPContext(context.Background(), appcontext.KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	})
	ctx = appcontext.SetClusterId(ctx, "cluster-123")

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(&openfgav1.ListStoresResponse{
		Stores: []*openfgav1.Store{{
			Id:   "store-123",
			Name: "test-org",
		}},
	}, nil).Once()

	client.EXPECT().ListUsers(mock.Anything, mock.MatchedBy(func(req *openfgav1.ListUsersRequest) bool {
		return req.StoreId == "store-123" &&
			req.Object.Type == "role" &&
			req.Object.Id == "core_platform-mesh_io_account/cluster-123/test-account/owner" &&
			req.Relation == "assignee"
	})).Return(&openfgav1.ListUsersResponse{
		Users: []*openfgav1.User{
			{User: &openfgav1.User_Object{Object: &openfgav1.Object{Type: "user", Id: "user1"}}},
			{User: &openfgav1.User_Object{Object: &openfgav1.Object{Type: "user", Id: "user2"}}},
		},
	}, nil).Once()

	client.EXPECT().ListUsers(mock.Anything, mock.MatchedBy(func(req *openfgav1.ListUsersRequest) bool {
		return req.StoreId == "store-123" &&
			req.Object.Type == "role" &&
			req.Object.Id == "core_platform-mesh_io_account/cluster-123/test-account/member" &&
			req.Relation == "assignee"
	})).Return(&openfgav1.ListUsersResponse{
		Users: []*openfgav1.User{
			{User: &openfgav1.User_Object{Object: &openfgav1.Object{Type: "user", Id: "user2"}}},
			{User: &openfgav1.User_Object{Object: &openfgav1.Object{Type: "user", Id: "user3"}}},
		},
	}, nil).Once()

	result, err := service.ListUsersWithRoleCounts(
		ctx,
		rCtx,
		[]string{"member"},
		[]string{"owner", "member", "owner", "invalid-role"},
	)

	assert.NoError(t, err)
	assert.Len(t, result.Users, 2)
	for _, user := range result.Users {
		assert.NotEqual(t, "user1", user.User.Email)
		assert.Len(t, user.Roles, 1)
		assert.Equal(t, "member", user.Roles[0].ID)
	}
	assert.Equal(t, []*graph.RoleCount{
		{
			Role: &graph.Role{
				ID:          "owner",
				DisplayName: "Owner",
				Description: "Full access to all resources within the account.",
			},
			Count: 2,
		},
		{
			Role: &graph.Role{
				ID:          "member",
				DisplayName: "Member",
				Description: "Limited access to resources within the account. Can view and interact with resources but cannot administrate them.",
			},
			Count: 2,
		},
	}, result.RoleCounts)
	assert.Equal(t, 1, rolesRetriever.calls)
}

func TestService_ListUsers_NoKCPContext(t *testing.T) {
	service, _ := createTestService(t)

	ctx := context.Background()

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	ai := &pmcorev1alpha1.AccountInfo{
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account: pmcorev1alpha1.AccountLocation{
				GeneratedClusterId: "cluster-123",
			},
		},
	}

	// Set cluster ID in context since it's now retrieved from context instead of accountinfo
	ctx = appcontext.SetClusterId(ctx, ai.Spec.Account.GeneratedClusterId)

	result, err := service.ListUsersWithRoleCounts(ctx, rCtx, []string{"owner"}, nil)

	assert.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "kcp user context")
}

func TestFilterAvailableRoles_WithFilters(t *testing.T) {
	log, _ := logger.New(logger.DefaultConfig())

	result := filterAvailableRoles([]string{"owner", "member", "invalid-role"}, []string{"owner", "member", "viewer"}, log)

	assert.Equal(t, []string{"owner", "member"}, result)
}

func TestService_GetRoles_Success(t *testing.T) {
	service, _ := createTestService(t)

	ctx := context.Background()
	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	result, err := service.GetRoles(ctx, rCtx)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.Len(t, result, 2)

	// Check the roles are properly mapped
	roleMap := make(map[string]*graph.Role)
	for _, role := range result {
		roleMap[role.ID] = role
	}

	ownerRole, exists := roleMap["owner"]
	assert.True(t, exists)
	assert.Equal(t, "owner", ownerRole.ID)
	assert.Equal(t, "Owner", ownerRole.DisplayName)

	memberRole, exists := roleMap["member"]
	assert.True(t, exists)
	assert.Equal(t, "member", memberRole.ID)
	assert.Equal(t, "Member", memberRole.DisplayName)
}

func TestService_AssignRolesToUsers_Success(t *testing.T) {
	service, client := createTestService(t)

	ctx := context.Background()
	ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	})
	log, _ := logger.New(logger.DefaultConfig())
	ctx = logger.SetLoggerInContext(ctx, log)

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	ai := &pmcorev1alpha1.AccountInfo{
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account: pmcorev1alpha1.AccountLocation{
				GeneratedClusterId: "cluster-123",
			},
		},
	}

	changes := []*graph.UserRoleChange{
		{
			UserID: "user1@example.com",
			Roles:  []string{"owner", "member"},
		},
	}

	storeID := "store-123"

	// Mock ListStores call for StoreHelper
	listStoresResponse := &openfgav1.ListStoresResponse{
		Stores: []*openfgav1.Store{
			{
				Id:   storeID,
				Name: "test-org",
			},
		},
	}
	client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(listStoresResponse, nil)

	// Mock Write calls for each role assignment (now writes 2 separate calls per role)
	// For 2 roles (owner, member), we expect 4 Write calls total (2 per role)
	client.EXPECT().Write(mock.Anything, mock.MatchedBy(func(req *openfgav1.WriteRequest) bool {
		return req.StoreId == storeID &&
			len(req.Writes.TupleKeys) == 1
	})).Return(&openfgav1.WriteResponse{}, nil).Times(4)

	// Set cluster ID in context since it's now retrieved from context instead of accountinfo
	ctx = appcontext.SetClusterId(ctx, ai.Spec.Account.GeneratedClusterId)

	result, err := service.AssignRolesToUsers(ctx, rCtx, changes, nil)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.True(t, result.Success)
	assert.Equal(t, 4, result.AssignedCount)
	assert.Empty(t, result.Errors)
}

func TestService_AssignRolesToUsers_InvalidRole(t *testing.T) {
	service, client := createTestService(t)

	ctx := context.Background()
	ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	})
	log, _ := logger.New(logger.DefaultConfig())
	ctx = logger.SetLoggerInContext(ctx, log)

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	ai := &pmcorev1alpha1.AccountInfo{
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account: pmcorev1alpha1.AccountLocation{
				GeneratedClusterId: "cluster-123",
			},
		},
	}

	changes := []*graph.UserRoleChange{
		{
			UserID: "user1@example.com",
			Roles:  []string{"owner", "admin"}, // admin is not in defaultRoles
		},
	}

	storeID := "store-123"

	// Mock ListStores call for StoreHelper
	listStoresResponse := &openfgav1.ListStoresResponse{
		Stores: []*openfgav1.Store{
			{
				Id:   storeID,
				Name: "test-org",
			},
		},
	}
	client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(listStoresResponse, nil)

	// Mock Write calls for owner role only (admin should be rejected) - now writes 2 separate calls per role
	// First call: assignee tuple
	client.EXPECT().Write(mock.Anything, mock.MatchedBy(func(req *openfgav1.WriteRequest) bool {
		return req.StoreId == storeID &&
			len(req.Writes.TupleKeys) == 1 &&
			req.Writes.TupleKeys[0].User == "user:user1@example.com" &&
			req.Writes.TupleKeys[0].Object == "role:core_platform-mesh_io_account/cluster-123/test-account/owner" &&
			req.Writes.TupleKeys[0].Relation == "assignee"
	})).Return(&openfgav1.WriteResponse{}, nil).Once()
	// Second call: role tuple
	client.EXPECT().Write(mock.Anything, mock.MatchedBy(func(req *openfgav1.WriteRequest) bool {
		return req.StoreId == storeID &&
			len(req.Writes.TupleKeys) == 1 &&
			req.Writes.TupleKeys[0].Relation == "owner"
	})).Return(&openfgav1.WriteResponse{}, nil).Once()

	// Set cluster ID in context since it's now retrieved from context instead of accountinfo
	ctx = appcontext.SetClusterId(ctx, ai.Spec.Account.GeneratedClusterId)

	result, err := service.AssignRolesToUsers(ctx, rCtx, changes, nil)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.False(t, result.Success)
	assert.Equal(t, 2, result.AssignedCount)
	assert.Len(t, result.Errors, 1)
	assert.Contains(t, result.Errors[0], "role 'admin' is not allowed")
}

func TestService_RemoveRole_Success(t *testing.T) {
	service, client := createTestService(t)

	ctx := context.Background()
	ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	})
	log, _ := logger.New(logger.DefaultConfig())
	ctx = logger.SetLoggerInContext(ctx, log)

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	ai := &pmcorev1alpha1.AccountInfo{
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account: pmcorev1alpha1.AccountLocation{
				GeneratedClusterId: "cluster-123",
			},
		},
	}

	input := graph.RemoveRoleInput{
		UserID: "user1@example.com",
		Role:   "owner",
	}

	storeID := "store-123"

	// Mock ListStores call for StoreHelper
	listStoresResponse := &openfgav1.ListStoresResponse{
		Stores: []*openfgav1.Store{
			{
				Id:   storeID,
				Name: "test-org",
			},
		},
	}
	client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(listStoresResponse, nil)

	// Mock Read call to check if tuple exists - returns tuple (role is assigned)
	readResponse := &openfgav1.ReadResponse{
		Tuples: []*openfgav1.Tuple{
			{
				Key: &openfgav1.TupleKey{
					User:     "user:user1@example.com",
					Relation: "assignee",
					Object:   "role:core_platform-mesh_io_account/cluster-123/test-account/owner",
				},
			},
		},
	}
	client.EXPECT().Read(mock.Anything, mock.MatchedBy(func(req *openfgav1.ReadRequest) bool {
		return req.StoreId == storeID &&
			req.TupleKey.User == "user:user1@example.com" &&
			req.TupleKey.Object == "role:core_platform-mesh_io_account/cluster-123/test-account/owner" &&
			req.TupleKey.Relation == "assignee"
	})).Return(readResponse, nil).Once()

	// Mock Write call for deletion
	client.EXPECT().Write(mock.Anything, mock.MatchedBy(func(req *openfgav1.WriteRequest) bool {
		return req.StoreId == storeID &&
			req.Deletes != nil &&
			len(req.Deletes.TupleKeys) == 1 &&
			req.Deletes.TupleKeys[0].User == "user:user1@example.com" &&
			req.Deletes.TupleKeys[0].Object == "role:core_platform-mesh_io_account/cluster-123/test-account/owner" &&
			req.Deletes.TupleKeys[0].Relation == "assignee"
	})).Return(&openfgav1.WriteResponse{}, nil).Once()

	// Set cluster ID in context since it's now retrieved from context instead of accountinfo
	ctx = appcontext.SetClusterId(ctx, ai.Spec.Account.GeneratedClusterId)

	result, err := service.RemoveRole(ctx, rCtx, input)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.True(t, result.Success)
	assert.True(t, result.WasAssigned)
	assert.Nil(t, result.Error)
}

func TestService_RemoveRole_RoleNotAssigned(t *testing.T) {
	service, client := createTestService(t)

	ctx := context.Background()
	ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	})
	log, _ := logger.New(logger.DefaultConfig())
	ctx = logger.SetLoggerInContext(ctx, log)

	rCtx := graph.ResourceContext{
		Group: "core.platform-mesh.io",
		Kind:  "Account",
		Resource: &graph.Resource{
			Name:      "test-account",
			Namespace: ptr.To("default"),
		},
		AccountPath: "test-account",
	}

	ai := &pmcorev1alpha1.AccountInfo{
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account: pmcorev1alpha1.AccountLocation{
				GeneratedClusterId: "cluster-123",
			},
		},
	}

	input := graph.RemoveRoleInput{
		UserID: "user1@example.com",
		Role:   "member",
	}

	storeID := "store-123"

	// Mock ListStores call for StoreHelper
	listStoresResponse := &openfgav1.ListStoresResponse{
		Stores: []*openfgav1.Store{
			{
				Id:   storeID,
				Name: "test-org",
			},
		},
	}
	client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(listStoresResponse, nil)

	// Mock Read call to check if tuple exists - returns empty (role is not assigned)
	readResponse := &openfgav1.ReadResponse{
		Tuples: []*openfgav1.Tuple{}, // Empty - no tuples found
	}
	client.EXPECT().Read(mock.Anything, mock.MatchedBy(func(req *openfgav1.ReadRequest) bool {
		return req.StoreId == storeID &&
			req.TupleKey.User == "user:user1@example.com" &&
			req.TupleKey.Object == "role:core_platform-mesh_io_account/cluster-123/test-account/member" &&
			req.TupleKey.Relation == "assignee"
	})).Return(readResponse, nil).Once()

	// No Write call should be made since the role wasn't assigned

	// Set cluster ID in context since it's now retrieved from context instead of accountinfo
	ctx = appcontext.SetClusterId(ctx, ai.Spec.Account.GeneratedClusterId)

	result, err := service.RemoveRole(ctx, rCtx, input)

	assert.NoError(t, err)
	assert.NotNil(t, result)
	assert.True(t, result.Success)      // Still successful since idempotent
	assert.False(t, result.WasAssigned) // But role wasn't assigned
	assert.Nil(t, result.Error)
}

func TestService_GetMyRoles(t *testing.T) {
	const (
		storeID   = "store-123"
		clusterID = "cluster-123"
		userMail  = "test@example.com"
		orgName   = "test-org"
	)

	// makeBaseCtx builds a context with all values GetMyRoles reads from context.
	makeBaseCtx := func() context.Context {
		ctx := context.Background()
		ctx = context.WithValue(ctx, keys.WebTokenCtxKey, jwt.WebToken{
			ParsedAttributes: jwt.ParsedAttributes{Mail: userMail},
		})
		ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{
			IDMTenant:        "test-tenant",
			OrganizationName: orgName,
		})
		ctx = appcontext.SetClusterId(ctx, clusterID)
		ctx = appcontext.SetAccountInfo(ctx, &pmcorev1alpha1.AccountInfo{
			Spec: pmcorev1alpha1.AccountInfoSpec{
				Account: pmcorev1alpha1.AccountLocation{
					OriginClusterId:    "origin-cluster-123",
					GeneratedClusterId: clusterID,
					Name:               "my-account",
				},
			},
		})
		return ctx
	}

	mockListStores := func(client *fgamocks.OpenFGAServiceClient) {
		client.EXPECT().ListStores(mock.Anything, mock.Anything).Return(&openfgav1.ListStoresResponse{
			Stores: []*openfgav1.Store{{Id: storeID, Name: orgName}},
		}, nil)
	}

	tests := []struct {
		name          string
		rctx          graph.ResourceContext
		setupCtx      func(context.Context) context.Context
		setupMocks    func(*fgamocks.OpenFGAServiceClient)
		expectedIDs   []string
		expectedError string
	}{
		{
			name: "Account kind, all roles allowed, no contextual tuples",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.MatchedBy(func(req *openfgav1.BatchCheckRequest) bool {
					if req.StoreId != storeID || len(req.Checks) != 2 {
						return false
					}
					for _, item := range req.Checks {
						if item.TupleKey.Object != "core_platform-mesh_io_account:"+clusterID+"/test-account" {
							return false
						}
						if item.TupleKey.User != "user:"+userMail {
							return false
						}
						// Account kind with no namespace: no contextual tuples
						if item.ContextualTuples != nil {
							return false
						}
					}
					return true
				})).Return(&openfgav1.BatchCheckResponse{
					Result: map[string]*openfgav1.BatchCheckSingleResult{
						"owner":  {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: true}},
						"member": {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: true}},
					},
				}, nil)
			},
			expectedIDs: []string{"owner", "member"},
		},
		{
			name: "colon in name and empty namespace, name encoded, no namespace segment",
			rctx: graph.ResourceContext{
				Group: "apps",
				Kind:  "Deployment",
				Resource: &graph.Resource{
					Name:      "big:deploy",
					Namespace: ptr.To(""),
				},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.MatchedBy(func(req *openfgav1.BatchCheckRequest) bool {
					for _, item := range req.Checks {
						if item.TupleKey.Object != "apps_deployment:"+clusterID+"/big%3Adeploy" {
							return false
						}
					}
					return len(req.Checks) == 2
				})).Return(&openfgav1.BatchCheckResponse{
					Result: map[string]*openfgav1.BatchCheckSingleResult{
						"owner":  {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: true}},
						"member": {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: false}},
					},
				}, nil)
			},
			expectedIDs: []string{"owner"},
		},
		{
			name: "apps/Deployment with namespace, only owner allowed, contextual tuples present",
			rctx: graph.ResourceContext{
				Group: "apps",
				Kind:  "Deployment",
				Resource: &graph.Resource{
					Name:      "my-deploy",
					Namespace: ptr.To("test-ns"),
				},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.MatchedBy(func(req *openfgav1.BatchCheckRequest) bool {
					if req.StoreId != storeID || len(req.Checks) != 2 {
						return false
					}
					for _, item := range req.Checks {
						if item.TupleKey.Object != "apps_deployment:"+clusterID+"/test-ns/my-deploy" {
							return false
						}
						if item.TupleKey.User != "user:"+userMail {
							return false
						}
						// Non-Account kind with namespace: contextual tuples required
						if item.ContextualTuples == nil || len(item.ContextualTuples.TupleKeys) == 0 {
							return false
						}
					}
					return true
				})).Return(&openfgav1.BatchCheckResponse{
					Result: map[string]*openfgav1.BatchCheckSingleResult{
						"owner":  {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: true}},
						"member": {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: false}},
					},
				}, nil)
			},
			expectedIDs: []string{"owner"},
		},
		{
			name: "none allowed, returns empty non-nil slice",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.Anything).Return(&openfgav1.BatchCheckResponse{
					Result: map[string]*openfgav1.BatchCheckSingleResult{
						"owner":  {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: false}},
						"member": {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: false}},
					},
				}, nil)
			},
			expectedIDs: []string{},
		},
		{
			name: "no roles defined, no BatchCheck call",
			rctx: graph.ResourceContext{
				Group:    "unknown.group.io",
				Kind:     "Unknown",
				Resource: &graph.Resource{Name: "some-resource"},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				// BatchCheck must NOT be called
			},
			expectedIDs: []string{},
		},
		{
			name: "BatchCheck error",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.Anything).Return(nil, fmt.Errorf("fga unavailable"))
			},
			expectedError: "failed to batch check roles",
		},
		{
			name: "missing result for a role",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.Anything).Return(&openfgav1.BatchCheckResponse{
					// only "owner" in result; "member" is absent
					Result: map[string]*openfgav1.BatchCheckSingleResult{
						"owner": {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: true}},
					},
				}, nil)
			},
			expectedError: "missing batch check result for role",
		},
		{
			name: "per-item error from BatchCheck",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(ctx context.Context) context.Context { return ctx },
			setupMocks: func(client *fgamocks.OpenFGAServiceClient) {
				mockListStores(client)
				client.EXPECT().BatchCheck(mock.Anything, mock.Anything).Return(&openfgav1.BatchCheckResponse{
					Result: map[string]*openfgav1.BatchCheckSingleResult{
						"owner": {CheckResult: &openfgav1.BatchCheckSingleResult_Allowed{Allowed: true}},
						"member": {CheckResult: &openfgav1.BatchCheckSingleResult_Error{
							Error: &openfgav1.CheckError{Message: "evaluation error"},
						}},
					},
				}, nil)
			},
			expectedError: "batch check failed for role",
		},
		{
			name: "missing web token in context",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(_ context.Context) context.Context {
				// Provide all context values except the web token
				ctx := context.Background()
				ctx = appcontext.SetKCPContext(ctx, appcontext.KCPContext{OrganizationName: orgName})
				ctx = appcontext.SetClusterId(ctx, clusterID)
				ctx = appcontext.SetAccountInfo(ctx, &pmcorev1alpha1.AccountInfo{})
				return ctx
			},
			setupMocks:    func(*fgamocks.OpenFGAServiceClient) {},
			expectedError: "failed to get web token from context",
		},
		{
			name: "missing KCP context",
			rctx: graph.ResourceContext{
				Group:    "core.platform-mesh.io",
				Kind:     "Account",
				Resource: &graph.Resource{Name: "test-account"},
			},
			setupCtx: func(_ context.Context) context.Context {
				// Provide web token but no KCP context
				ctx := context.Background()
				ctx = context.WithValue(ctx, keys.WebTokenCtxKey, jwt.WebToken{
					ParsedAttributes: jwt.ParsedAttributes{Mail: userMail},
				})
				ctx = appcontext.SetClusterId(ctx, clusterID)
				ctx = appcontext.SetAccountInfo(ctx, &pmcorev1alpha1.AccountInfo{})
				return ctx
			},
			setupMocks:    func(*fgamocks.OpenFGAServiceClient) {},
			expectedError: "failed to get kcp user context",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service, client := createTestService(t)
			ctx := tt.setupCtx(makeBaseCtx())
			tt.setupMocks(client)

			result, err := service.GetMyRoles(ctx, tt.rctx)

			if tt.expectedError != "" {
				assert.Error(t, err)
				assert.Nil(t, result)
				assert.Contains(t, err.Error(), tt.expectedError)
				return
			}

			assert.NoError(t, err)
			assert.NotNil(t, result)
			assert.Len(t, result, len(tt.expectedIDs))
			for i, id := range tt.expectedIDs {
				assert.Equal(t, id, result[i].ID)
			}
		})
	}
}
