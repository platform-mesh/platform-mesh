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

package subroutine_test

import (
	"context"
	"slices"
	"testing"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	language "github.com/openfga/language/pkg/go/transformer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger/testlogger"
	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine"
	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine/mocks"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"

	"github.com/kcp-dev/logicalcluster/v3"
)

var coreModule = `
module core

type user

type role
  relations
	define assignee: [user,user:*]

type core_platform-mesh_io_account
	relations
		define owner: [role#assignee]
		define member: [role#assignee]
`

var extensionModel = `
module extension

extend type role
  relations
	define extensions: assignee
`

var mergedModule = `model
  schema 1.2

type core_platform-mesh_io_account
  relations
    define member: [role#assignee]
    define owner: [role#assignee]
    define create_core_namespaces: owner
    define list_core_namespaces: member
    define watch_core_namespaces: member

type role
  relations
    define assignee: [user, user:*]
    define extensions: assignee

type user

type core_namespace
  relations
    define delete: member
    define get: member
    define get_iam_roles: member
    define get_iam_users: member
    define manage_iam_roles: owner
    define member: [role#assignee] or owner or member from parent
    define owner: [role#assignee] or owner from parent
    define parent: [core_platform-mesh_io_account]
    define patch: member
    define update: member
    define watch: member
`

func TestAuthorizationModelGetName(t *testing.T) {
	subroutine := subroutine.NewAuthorizationModelSubroutine(nil, nil, nil, nil, nil)
	assert.Equal(t, "AuthorizationModel", subroutine.GetName())
}

func TestAuthorizationModelProcess(t *testing.T) {
	tests := []struct {
		name           string
		store          *pmopenfgav1alpha1.Store
		fgaMocks       func(*mocks.MockOpenFGAServiceClient)
		kcpHelperMocks func(*mocks.MockLister)
		mgrMocks       func(*mocks.MockManager)
		discoveryMocks func(*mocks.MockDiscoveryInterface)
		expectError    bool
	}{
		{
			name: "should reconcile and apply the merged model",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{
					Name: "store",
				},
				Spec: pmopenfgav1alpha1.StoreSpec{
					CoreModule: coreModule,
				},
				Status: pmopenfgav1alpha1.StoreStatus{
					StoreID: "id",
				},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						am := ol.(*pmopenfgav1alpha1.AuthorizationModelList)
						am.Items = []pmopenfgav1alpha1.AuthorizationModel{
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "store",
										Cluster: "path",
									},
								},
							},
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "store",
										Cluster: "path",
									},
								},
							},
						}
						return nil
					},
				).Once()
			},
			fgaMocks: func(fga *mocks.MockOpenFGAServiceClient) {
				fga.EXPECT().WriteAuthorizationModel(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, wamr *openfgav1.WriteAuthorizationModelRequest, co ...grpc.CallOption) (*openfgav1.WriteAuthorizationModelResponse, error) {
						m := openfgav1.AuthorizationModel{
							SchemaVersion:   wamr.SchemaVersion,
							TypeDefinitions: wamr.TypeDefinitions,
							Conditions:      wamr.Conditions,
							Id:              "id",
						}

						raw, err := protojson.Marshal(&m)
						assert.NoError(t, err)

						dsl, err := language.TransformJSONStringToDSL(string(raw))
						assert.NoError(t, err)

						assert.Equal(t, mergedModule, *dsl)

						return &openfgav1.WriteAuthorizationModelResponse{AuthorizationModelId: "id"}, nil
					},
				)
			},
		},
		{
			name: "should reconcile and not patch the model in case they are equal",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{
					Name: "store",
				},
				Spec: pmopenfgav1alpha1.StoreSpec{
					CoreModule: coreModule,
				},
				Status: pmopenfgav1alpha1.StoreStatus{
					StoreID:              "id",
					AuthorizationModelID: "id",
				},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						am := ol.(*pmopenfgav1alpha1.AuthorizationModelList)
						am.Items = []pmopenfgav1alpha1.AuthorizationModel{
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "store",
										Cluster: "path",
									},
								},
							},
						}
						return nil
					},
				).Once()
			},
			fgaMocks: func(fga *mocks.MockOpenFGAServiceClient) {
				// Simulate the same module transformation process as the actual code
				moduleFiles := []language.ModuleFile{
					{
						Name:     "/store.fga",
						Contents: coreModule,
					},
					{
						Name:     "/.fga",
						Contents: extensionModel,
					},
					{
						Name: "internal_core_types_namespaces.fga",
						Contents: `module namespaces

extend type core_platform-mesh_io_account
	relations
		define create_core_namespaces: owner
		define list_core_namespaces: member
		define watch_core_namespaces: member

type core_namespace
	relations
		define parent: [core_platform-mesh_io_account]
		define member: [role#assignee] or owner or member from parent
		define owner: [role#assignee] or owner from parent

		define get: member
		define update: member
		define delete: member
		define patch: member
		define watch: member

		define manage_iam_roles: owner
		define get_iam_roles: member
		define get_iam_users: member
`,
					},
				}

				model, err := language.TransformModuleFilesToModel(moduleFiles, "1.2")
				assert.NoError(t, err)

				fga.EXPECT().ReadAuthorizationModel(mock.Anything, mock.Anything).Return(&openfgav1.ReadAuthorizationModelResponse{
					AuthorizationModel: model,
				}, nil)
			},
		},
		{
			name: "should stop reconciliation if the authorization model is not found",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{
					Name: "store",
				},
				Spec: pmopenfgav1alpha1.StoreSpec{
					CoreModule: coreModule,
				},
				Status: pmopenfgav1alpha1.StoreStatus{
					StoreID:              "id",
					AuthorizationModelID: "id",
				},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						am := ol.(*pmopenfgav1alpha1.AuthorizationModelList)
						am.Items = []pmopenfgav1alpha1.AuthorizationModel{
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "store",
										Cluster: "path",
									},
								},
							},
						}
						return nil
					},
				).Once()
			},
			fgaMocks: func(fga *mocks.MockOpenFGAServiceClient) {
				fga.EXPECT().ReadAuthorizationModel(mock.Anything, mock.Anything).Return(nil, errors.New("error"))
			},
			expectError: true,
		},
		{
			name: "should stop reconciliation for invalid model",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{
					Name: "store",
				},
				Status: pmopenfgav1alpha1.StoreStatus{
					StoreID: "id",
				},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						am := ol.(*pmopenfgav1alpha1.AuthorizationModelList)
						am.Items = []pmopenfgav1alpha1.AuthorizationModel{
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "store",
										Cluster: "path",
									},
								},
							},
						}
						return nil
					},
				).Once()
			},
			expectError: true,
		},
		{
			name: "should stop reconciliation for failing write",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{
					Name: "store",
				},
				Spec: pmopenfgav1alpha1.StoreSpec{
					CoreModule: coreModule,
				},
				Status: pmopenfgav1alpha1.StoreStatus{
					StoreID: "id",
				},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						am := ol.(*pmopenfgav1alpha1.AuthorizationModelList)
						am.Items = []pmopenfgav1alpha1.AuthorizationModel{
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "store",
										Cluster: "path",
									},
								},
							},
						}
						return nil
					},
				).Once()
			},
			fgaMocks: func(fga *mocks.MockOpenFGAServiceClient) {
				fga.EXPECT().WriteAuthorizationModel(mock.Anything, mock.Anything).Return(nil, errors.New("error"))
			},
			expectError: true,
		},
		{
			name: "non-matching authorization model is filtered",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "orgs"},
				Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "id"},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						am := ol.(*pmopenfgav1alpha1.AuthorizationModelList)
						am.Items = []pmopenfgav1alpha1.AuthorizationModel{
							{
								Spec: pmopenfgav1alpha1.AuthorizationModelSpec{
									Model: extensionModel,
									StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{
										Name:    "different-store",
										Cluster: "path",
									},
								},
							},
						}
						return nil
					},
				).Once()
			},
			discoveryMocks: func(d *mocks.MockDiscoveryInterface) {},
			fgaMocks: func(fga *mocks.MockOpenFGAServiceClient) {
				fga.EXPECT().WriteAuthorizationModel(mock.Anything, mock.Anything).Return(
					&openfgav1.WriteAuthorizationModelResponse{AuthorizationModelId: "new-id"}, nil,
				)
			},
			expectError: false,
		},
		{
			name: "discovery returns namespaced and grouped resources",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "store"},
				Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "id"},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						return nil
					},
				).Once()
			},
			discoveryMocks: func(d *mocks.MockDiscoveryInterface) {
				d.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(&metav1.APIResourceList{
					GroupVersion: "apps/v1",
					APIResources: []metav1.APIResource{
						{Name: "deployments", SingularName: "deployment", Namespaced: true, Group: ""},
						{Name: "daemonsets", SingularName: "daemonset", Namespaced: false, Group: "apps"},
					},
				}, nil).Once()
				d.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(&metav1.APIResourceList{}, nil).Maybe()
			},
			expectError: true,
		},
		{
			name: "core discoverAndRender fails",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "store"},
				Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "id"},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						return nil
					},
				).Once()
			},
			discoveryMocks: func(d *mocks.MockDiscoveryInterface) {
				d.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(nil, errors.New("discovery unavailable")).Once()
			},
			expectError: true,
		},
		{
			name: "privileged discoverAndRender fails",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "store"},
				Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "id"},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						return nil
					},
				).Once()
			},
			discoveryMocks: func(d *mocks.MockDiscoveryInterface) {
				// 5 core groupVersions succeed, then 1 privileged groupVersion fails
				d.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(&metav1.APIResourceList{}, nil).Times(5)
				d.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(nil, errors.New("privileged discovery unavailable")).Once()
			},
			expectError: true,
		},
		{
			name: "ParseGroupVersion fails for returned resource list",
			store: &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "store"},
				Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "id"},
			},
			kcpHelperMocks: func(kcpHelper *mocks.MockLister) {
				kcpHelper.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
					func(ctx context.Context, ol ctrlruntimeclient.ObjectList, lo ...ctrlruntimeclient.ListOption) error {
						return nil
					},
				).Once()
			},
			discoveryMocks: func(d *mocks.MockDiscoveryInterface) {
				// GroupVersion with more than one slash is invalid for schema.ParseGroupVersion
				d.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(&metav1.APIResourceList{
					GroupVersion: "a/b/c/d",
					APIResources: []metav1.APIResource{{Name: "pods", SingularName: "pod"}},
				}, nil).Once()
			},
			expectError: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fga := mocks.NewMockOpenFGAServiceClient(t)
			if test.fgaMocks != nil {
				test.fgaMocks(fga)
			}

			manager := mocks.NewMockManager(t)
			if test.mgrMocks != nil {
				test.mgrMocks(manager)
			}

			cluster := mocks.NewMockCluster(t)
			client := mocks.NewMockClient(t)

			kcpHelper := mocks.NewMockLister(t)
			if test.kcpHelperMocks != nil {
				test.kcpHelperMocks(kcpHelper)
			}

			manager.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil).Maybe()
			cluster.EXPECT().GetClient().Return(client).Maybe()

			logger := testlogger.New()

			ctrlManager := mocks.NewMockCTRLManager(t)
			manager.EXPECT().GetLocalManager().Return(ctrlManager).Maybe()
			ctrlManager.EXPECT().GetConfig().Return(&rest.Config{}).Maybe()

			discoveryMock := mocks.NewMockDiscoveryInterface(t)
			if test.discoveryMocks != nil {
				test.discoveryMocks(discoveryMock)
			} else {
				discoveryMock.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(&metav1.APIResourceList{
					APIResources: []metav1.APIResource{
						{
							Name:         "namespaces",
							SingularName: "namespace",
							Namespaced:   false,
							Group:        "",
						},
					},
				}, nil).Once().Maybe()
				discoveryMock.EXPECT().ServerResourcesForGroupVersion(mock.Anything).Return(&metav1.APIResourceList{}, nil).Maybe()
			}

			subroutine := subroutine.NewAuthorizationModelSubroutine(fga, manager, kcpHelper, func(cfg *rest.Config) discovery.DiscoveryInterface { return discoveryMock }, logger.Logger)
			ctx := mccontext.WithCluster(context.Background(), config.StoreClusterName(logicalcluster.Name("path").String()))

			_, err := subroutine.Process(ctx, test.store)
			if test.expectError {
				assert.Error(t, err)
			} else {
				assert.Nil(t, err)
			}
		})
	}
}

// TestAuthorizationModelSelfSubjectReviewCreateOverride verifies that the
// core-generation override grants members create on selfsubject reviews while
// leaving other cluster-scoped resources at the default owner-only.
func TestAuthorizationModelSelfSubjectReviewCreateOverride(t *testing.T) {
	store := &pmopenfgav1alpha1.Store{
		ObjectMeta: metav1.ObjectMeta{Name: "store"},
		Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
		Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "id"},
	}

	fga := mocks.NewMockOpenFGAServiceClient(t)
	var dsl string
	fga.EXPECT().WriteAuthorizationModel(mock.Anything, mock.Anything).RunAndReturn(
		func(ctx context.Context, wamr *openfgav1.WriteAuthorizationModelRequest, co ...grpc.CallOption) (*openfgav1.WriteAuthorizationModelResponse, error) {
			m := openfgav1.AuthorizationModel{
				SchemaVersion:   wamr.SchemaVersion,
				TypeDefinitions: wamr.TypeDefinitions,
				Conditions:      wamr.Conditions,
				Id:              "id",
			}
			raw, err := protojson.Marshal(&m)
			assert.NoError(t, err)
			out, err := language.TransformJSONStringToDSL(string(raw))
			assert.NoError(t, err)
			dsl = *out
			return &openfgav1.WriteAuthorizationModelResponse{AuthorizationModelId: "id"}, nil
		},
	)

	kcpHelper := mocks.NewMockLister(t)
	kcpHelper.EXPECT().List(mock.Anything, mock.Anything).Return(nil).Once()

	discoveryMock := mocks.NewMockDiscoveryInterface(t)
	discoveryMock.EXPECT().ServerResourcesForGroupVersion(mock.Anything).RunAndReturn(
		func(gv string) (*metav1.APIResourceList, error) {
			switch gv {
			case "authorization.k8s.io/v1":
				return &metav1.APIResourceList{
					GroupVersion: "authorization.k8s.io/v1",
					APIResources: []metav1.APIResource{
						{Name: "selfsubjectaccessreviews", SingularName: "selfsubjectaccessreview", Namespaced: false},
						{Name: "selfsubjectrulesreviews", SingularName: "selfsubjectrulesreview", Namespaced: false},
						// cluster-scoped, not overridden -> must stay owner
						{Name: "subjectaccessreviews", SingularName: "subjectaccessreview", Namespaced: false},
					},
				}, nil
			default:
				return &metav1.APIResourceList{}, nil
			}
		},
	)

	manager := mocks.NewMockManager(t)
	ctrlManager := mocks.NewMockCTRLManager(t)
	manager.EXPECT().GetLocalManager().Return(ctrlManager).Maybe()
	ctrlManager.EXPECT().GetConfig().Return(&rest.Config{}).Maybe()

	logger := testlogger.New()
	sub := subroutine.NewAuthorizationModelSubroutine(fga, manager, kcpHelper, func(cfg *rest.Config) discovery.DiscoveryInterface { return discoveryMock }, logger.Logger)
	ctx := mccontext.WithCluster(context.Background(), config.StoreClusterName(logicalcluster.Name("path").String()))

	_, err := sub.Process(ctx, store)
	assert.NoError(t, err)

	assert.Contains(t, dsl, "define create_thorization_k8s_io_selfsubjectaccessreviews: member")
	assert.Contains(t, dsl, "define create_uthorization_k8s_io_selfsubjectrulesreviews: member")
	// non-overridden cluster-scoped resource keeps the owner-only default
	assert.Contains(t, dsl, "define create_authorization_k8s_io_subjectaccessreviews: owner")
}

// Reordered module lists must not create new immutable models, while permission
// changes must still publish a new model.
func TestAuthorizationModelProcessModuleOrder(t *testing.T) {
	const firstModule = "module first\n\ntype first_resource\n"
	const secondModule = "module second\n\ntype second_resource\n"
	for _, changed := range []bool{false, true} {
		name := "unchanged permissions"
		if changed {
			name = "changed permissions"
		}
		t.Run(name, func(t *testing.T) {
			store := &pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "orgs"},
				Spec:       pmopenfgav1alpha1.StoreSpec{CoreModule: coreModule},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "store-id", AuthorizationModelID: "current-id"},
			}
			current, err := language.TransformModuleFilesToModel([]language.ModuleFile{
				{Name: "/orgs.fga", Contents: coreModule},
				{Name: "/first.fga", Contents: firstModule},
				{Name: "/second.fga", Contents: secondModule},
			}, "1.2")
			require.NoError(t, err)
			current.Id = "current-id"
			slices.Reverse(current.TypeDefinitions)
			if changed {
				for _, td := range current.TypeDefinitions {
					if td.Type == "core_platform-mesh_io_account" {
						// The stored owner permission differs from the desired role assignment.
						td.Relations["owner"] = &openfgav1.Userset{Userset: &openfgav1.Userset_ComputedUserset{
							ComputedUserset: &openfgav1.ObjectRelation{Relation: "member"},
						}}
					}
				}
			}
			fga := mocks.NewMockOpenFGAServiceClient(t)
			fga.EXPECT().ReadAuthorizationModel(mock.Anything, mock.Anything).RunAndReturn(
				func(context.Context, *openfgav1.ReadAuthorizationModelRequest, ...grpc.CallOption) (*openfgav1.ReadAuthorizationModelResponse, error) {
					return &openfgav1.ReadAuthorizationModelResponse{AuthorizationModel: proto.Clone(current).(*openfgav1.AuthorizationModel)}, nil
				},
			).Twice()
			if changed {
				fga.EXPECT().WriteAuthorizationModel(mock.Anything, mock.Anything).RunAndReturn(
					func(_ context.Context, request *openfgav1.WriteAuthorizationModelRequest, _ ...grpc.CallOption) (*openfgav1.WriteAuthorizationModelResponse, error) {
						current = &openfgav1.AuthorizationModel{
							Id: "new-id", SchemaVersion: request.SchemaVersion,
							TypeDefinitions: request.TypeDefinitions, Conditions: request.Conditions,
						}
						return &openfgav1.WriteAuthorizationModelResponse{AuthorizationModelId: "new-id"}, nil
					},
				).Once()
			}
			lister := mocks.NewMockLister(t)
			calls := 0
			lister.EXPECT().List(mock.Anything, mock.Anything).RunAndReturn(
				func(_ context.Context, list ctrlruntimeclient.ObjectList, _ ...ctrlruntimeclient.ListOption) error {
					models := []pmopenfgav1alpha1.AuthorizationModel{
						{ObjectMeta: metav1.ObjectMeta{Name: "first"}, Spec: pmopenfgav1alpha1.AuthorizationModelSpec{Model: firstModule, StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{Name: "orgs", Cluster: "path"}}},
						{ObjectMeta: metav1.ObjectMeta{Name: "second"}, Spec: pmopenfgav1alpha1.AuthorizationModelSpec{Model: secondModule, StoreRef: pmopenfgav1alpha1.WorkspaceStoreRef{Name: "orgs", Cluster: "path"}}},
					}
					if calls%2 == 1 {
						slices.Reverse(models)
					}
					calls++
					list.(*pmopenfgav1alpha1.AuthorizationModelList).Items = models
					return nil
				},
			).Twice()
			processor := subroutine.NewAuthorizationModelSubroutine(fga, nil, lister, nil, testlogger.New().Logger)
			ctx := mccontext.WithCluster(context.Background(), config.StoreClusterName("path"))
			for range 2 {
				_, err = processor.Process(ctx, store)
				require.NoError(t, err)
			}
			if changed {
				assert.Equal(t, "new-id", store.Status.AuthorizationModelID)
			} else {
				fga.AssertNotCalled(t, "WriteAuthorizationModel", mock.Anything, mock.Anything)
				assert.Equal(t, "current-id", store.Status.AuthorizationModelID)
			}
		})
	}
}
