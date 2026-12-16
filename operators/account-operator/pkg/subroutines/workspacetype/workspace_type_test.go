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

package workspacetype_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/mocks"
	"go.platform-mesh.io/account-operator/pkg/subroutines/workspacetype"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"

	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestName(t *testing.T) {
	s := workspacetype.New(nil)
	assert.Equal(t, workspacetype.SubroutineName, s.GetName())
}

func TestFinalizer(t *testing.T) {
	s := workspacetype.New(nil)
	assert.Equal(t, []string{workspacetype.SubroutineFinalizer}, s.Finalizers(&pmcorev1alpha1.Account{Spec: pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg}}))
}

func TestFinalize(t *testing.T) {
	testCases := []struct {
		name        string
		obj         *pmcorev1alpha1.Account
		k8sMocks    func(client *mocks.Client)
		expectError bool
	}{
		{
			name: "should delete all workspacetypes",
			obj: &pmcorev1alpha1.Account{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: pmcorev1alpha1.AccountSpec{
					Type: pmcorev1alpha1.AccountTypeOrg,
				},
			},
			k8sMocks: func(client *mocks.Client) {
				client.EXPECT().
					Delete(mock.Anything, mock.Anything, mock.Anything).
					Return(nil).
					Times(3)
			},
		},
		{
			name: "should ignore not found errors",
			obj: &pmcorev1alpha1.Account{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: pmcorev1alpha1.AccountSpec{
					Type: pmcorev1alpha1.AccountTypeOrg,
				},
			},
			k8sMocks: func(client *mocks.Client) {
				client.EXPECT().
					Delete(mock.Anything, mock.Anything, mock.Anything).
					Return(apierrors.NewNotFound(schema.GroupResource{}, "not found")).
					Times(3)
			},
		},
		{
			name: "should error out in case of other errors",
			obj: &pmcorev1alpha1.Account{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: pmcorev1alpha1.AccountSpec{
					Type: pmcorev1alpha1.AccountTypeOrg,
				},
			},
			k8sMocks: func(client *mocks.Client) {
				client.EXPECT().
					Delete(mock.Anything, mock.Anything, mock.Anything).
					Return(errors.New("some error"))
			},
			expectError: true,
		},
	}
	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			cl := mocks.NewClient(t)
			cluster := mocks.NewCluster(t)
			mgr := mocks.NewManager(t)
			if test.k8sMocks != nil {
				test.k8sMocks(cl)
			}
			mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
			cluster.EXPECT().GetClient().Return(cl)
			cluster.EXPECT().GetAPIReader().Return(placementReader(t, "root:orgs"))

			s := workspacetype.New(mgr)

			ctx := t.Context()

			_, finalizeErr := s.Finalize(ctx, test.obj)
			if test.expectError {
				assert.Error(t, finalizeErr)
			} else {
				assert.NoError(t, finalizeErr)
			}
		})
	}
}

func TestProcess(t *testing.T) {
	testCases := []struct {
		name        string
		obj         *pmcorev1alpha1.Account
		k8sMocks    func(client *mocks.Client)
		expectError bool
	}{
		{
			name: "",
			obj: &pmcorev1alpha1.Account{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test",
				},
				Spec: pmcorev1alpha1.AccountSpec{
					Type: pmcorev1alpha1.AccountTypeOrg,
				},
			},
			k8sMocks: func(client *mocks.Client) {
				client.EXPECT().
					Get(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
					Return(apierrors.NewNotFound(schema.GroupResource{}, "not found")).
					Times(3)

				client.EXPECT().
					Create(mock.Anything, mock.Anything, mock.Anything).
					Return(nil).
					Times(3)
			},
		},
	}
	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			cl := mocks.NewClient(t)
			cluster := mocks.NewCluster(t)
			mgr := mocks.NewManager(t)
			if test.k8sMocks != nil {
				test.k8sMocks(cl)
			}
			mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
			cluster.EXPECT().GetClient().Return(cl)
			cluster.EXPECT().GetAPIReader().Return(placementReader(t, "root:orgs"))

			s := workspacetype.New(mgr)

			_, processErr := s.Process(t.Context(), test.obj)
			if test.expectError {
				assert.Error(t, processErr)
			} else {
				assert.NoError(t, processErr)
			}
		})
	}
}

func TestProcess_PreservesAuthenticationConfigurations(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))

	existingAuthConfigs := []kcptenancyv1alpha1.AuthenticationConfigurationReference{
		{Name: "existing-auth-config"},
	}

	existingOrgWst := &kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: "test-org"},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			AuthenticationConfigurations: existingAuthConfigs,
		},
	}
	existingAccWst := &kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: "test-acc"},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			AuthenticationConfigurations: existingAuthConfigs,
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(existingOrgWst, existingAccWst).
		Build()

	cluster := mocks.NewCluster(t)
	mgr := mocks.NewManager(t)
	mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
	cluster.EXPECT().GetClient().Return(fakeClient)
	cluster.EXPECT().GetAPIReader().Return(placementReader(t, "root:orgs"))

	s := workspacetype.New(mgr)

	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
	}

	_, err := s.Process(t.Context(), account)
	require.Nil(t, err)

	updatedOrgWst := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, fakeClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "test-org"}, updatedOrgWst))
	assert.Equal(t, existingAuthConfigs, updatedOrgWst.Spec.AuthenticationConfigurations,
		"AuthenticationConfigurations should be preserved on org workspace type")

	updatedAccWst := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, fakeClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "test-acc"}, updatedAccWst))
	assert.Equal(t, existingAuthConfigs, updatedAccWst.Spec.AuthenticationConfigurations,
		"AuthenticationConfigurations should be preserved on account workspace type")
}

func TestProcess_InheritsOrgAuthenticationConfigurations(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))

	orgAuthConfigs := []kcptenancyv1alpha1.AuthenticationConfigurationReference{{Name: "test"}}
	ownAuthConfigs := []kcptenancyv1alpha1.AuthenticationConfigurationReference{{Name: "own"}}
	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(
			// The keycloak operator configured the org and account types, but
			// the provider type is new.
			&kcptenancyv1alpha1.WorkspaceType{
				ObjectMeta: metav1.ObjectMeta{Name: "test-org"},
				Spec:       kcptenancyv1alpha1.WorkspaceTypeSpec{AuthenticationConfigurations: orgAuthConfigs},
			},
			&kcptenancyv1alpha1.WorkspaceType{
				ObjectMeta: metav1.ObjectMeta{Name: "test-account"},
				Spec:       kcptenancyv1alpha1.WorkspaceTypeSpec{AuthenticationConfigurations: ownAuthConfigs},
			},
		).
		Build()

	cluster := mocks.NewCluster(t)
	mgr := mocks.NewManager(t)
	mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
	cluster.EXPECT().GetClient().Return(fakeClient)
	cluster.EXPECT().GetAPIReader().Return(placementReader(t, "root:orgs"))

	_, err := workspacetype.New(mgr).Process(t.Context(), &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
	})
	require.NoError(t, err)

	provider := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, fakeClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "test-provider"}, provider))
	assert.Equal(t, orgAuthConfigs, provider.Spec.AuthenticationConfigurations, "a new type gets the org's authentication configurations")

	account := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, fakeClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "test-account"}, account))
	assert.Equal(t, ownAuthConfigs, account.Spec.AuthenticationConfigurations, "configurations a type has are kept")
}

func TestWorkspaceTypesWithoutPathAlias(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	cluster := mocks.NewCluster(t)
	cluster.EXPECT().GetClient().Return(client).Twice()
	cluster.EXPECT().GetAPIReader().Return(placementReader(t, "root:orgs")).Twice()
	mgr := mocks.NewManager(t)
	ctx := mccontext.WithCluster(t.Context(), "orgs-generated-id")
	mgr.EXPECT().ClusterFromContext(ctx).Return(cluster, nil).Twice()
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
	}
	s := workspacetype.New(mgr)
	_, err := s.Process(ctx, account)
	require.NoError(t, err)
	for _, name := range []string{"org-a-org", "org-a-account", "org-a-provider"} {
		require.NoError(t, client.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &kcptenancyv1alpha1.WorkspaceType{}))
	}
	_, err = s.Finalize(ctx, account)
	require.NoError(t, err)
	var remaining kcptenancyv1alpha1.WorkspaceTypeList
	require.NoError(t, client.List(ctx, &remaining))
	assert.Empty(t, remaining.Items)
}

func TestProcess_ProviderWorkspaceType(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
	client := fake.NewClientBuilder().WithScheme(scheme).Build()
	cluster := mocks.NewCluster(t)
	cluster.EXPECT().GetClient().Return(client)
	cluster.EXPECT().GetAPIReader().Return(placementReader(t, "root:orgs"))
	mgr := mocks.NewManager(t)
	mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)

	s := workspacetype.New(mgr)
	_, err := s.Process(t.Context(), &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
	})
	require.NoError(t, err)

	orgs := func(name string) kcptenancyv1alpha1.WorkspaceTypeReference {
		return kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(name), Path: "root:orgs"}
	}

	provider := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, client.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "org-a-provider"}, provider))
	assert.Equal(t, "org-a", provider.Labels["core.platform-mesh.io/org"])
	assert.Equal(t, []kcptenancyv1alpha1.WorkspaceTypeReference{
		{Name: "provider", Path: "root"},
	}, provider.Spec.Extend.With)
	assert.Equal(t, []kcptenancyv1alpha1.WorkspaceTypeReference{orgs("org-a-org"), orgs("org-a-account")}, provider.Spec.LimitAllowedParents.Types)
	require.NotNil(t, provider.Spec.LimitAllowedChildren)
	assert.True(t, provider.Spec.LimitAllowedChildren.None, "provider Accounts cannot have children")
	assert.Nil(t, provider.Spec.DefaultChildWorkspaceType)

	// Organizations and accounts allow provider Accounts as children.
	for _, name := range []string{"org-a-org", "org-a-account"} {
		wst := &kcptenancyv1alpha1.WorkspaceType{}
		require.NoError(t, client.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, wst))
		assert.Equal(t, []kcptenancyv1alpha1.WorkspaceTypeReference{orgs("org-a-account"), orgs("org-a-provider")}, wst.Spec.LimitAllowedChildren.Types, name)
	}
}

func placementReader(t *testing.T, path string) ctrlruntimeclient.Reader {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, kcpcorev1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(&kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        kcpcorev1alpha1.LogicalClusterName,
			Annotations: map[string]string{kcpcore.LogicalClusterPathAnnotationKey: path},
		},
	}).Build()
}

func TestWorkspaceTypesRequireOrgPlacement(t *testing.T) {
	for _, test := range []struct {
		name          string
		path          string
		errorText     string
		finalizeError bool
	}{
		{name: "outside root:orgs", path: "root:other", errorText: "root:other"},
		{name: "missing path", errorText: kcpcore.LogicalClusterPathAnnotationKey, finalizeError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			cluster := mocks.NewCluster(t)
			cluster.EXPECT().GetAPIReader().Return(placementReader(t, test.path)).Twice()
			mgr := mocks.NewManager(t)
			mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil).Twice()
			account := &pmcorev1alpha1.Account{
				ObjectMeta: metav1.ObjectMeta{Name: "org-a"},
				Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
			}
			// No writable client may be obtained for an invalid or unknown placement.
			s := workspacetype.New(mgr)
			_, err := s.Process(t.Context(), account)
			require.ErrorContains(t, err, test.errorText)
			_, err = s.Finalize(t.Context(), account)
			if test.finalizeError {
				require.ErrorContains(t, err, test.errorText)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
