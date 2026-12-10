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

package controller

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/pm-authentication-operator/internal/subroutine/mocks"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const testCluster = multicluster.ClusterName("cluster-acme")

func fakeClient(objs ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	scheme := runtime.NewScheme()
	utilruntime.Must(pmcorev1alpha1.AddToScheme(scheme))
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func orgAccountInfo(name string) *pmcorev1alpha1.AccountInfo {
	return &pmcorev1alpha1.AccountInfo{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: pmcorev1alpha1.AccountInfoSpec{
			Account:      pmcorev1alpha1.AccountLocation{Name: "acme", Type: pmcorev1alpha1.AccountTypeOrg},
			Organization: pmcorev1alpha1.AccountLocation{Name: "acme", Type: pmcorev1alpha1.AccountTypeOrg},
			OIDC: &pmcorev1alpha1.OIDCInfo{
				IssuerURL: "https://idp.example",
				Clients:   map[string]pmcorev1alpha1.ClientInfo{"kubectl": {ClientID: "kubectl-client"}},
			},
		},
	}
}

// newReconciler returns a reconciler whose engaged cluster holds
// workspaceObjs, and the client of root:orgs it writes to.
func newReconciler(t *testing.T, workspaceObjs ...ctrlruntimeclient.Object) (*AccountInfoReconciler, ctrlruntimeclient.Client) {
	t.Helper()

	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)

	orgsClient := fakeClient()
	cluster := mocks.NewMockCluster(t)
	cluster.EXPECT().GetClient().Return(fakeClient(workspaceObjs...)).Maybe()
	mgr := mocks.NewMockManager(t)
	mgr.EXPECT().GetCluster(mock.Anything, testCluster).Return(cluster, nil).Maybe()
	clientGetter := mocks.NewMockKCPClientGetter(t)
	clientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, config.OrgsClusterPath).Return(orgsClient, nil).Maybe()

	cfg := config.NewConfig()
	return NewAccountInfoReconciler(log, mgr, clientGetter, cfg), orgsClient
}

func request(name string) mcreconcile.Request {
	return mcreconcile.Request{
		ClusterName: testCluster,
		Request:     ctrl.Request{NamespacedName: types.NamespacedName{Name: name}},
	}
}

func wacExists(t *testing.T, cl ctrlruntimeclient.Client, name string) bool {
	t.Helper()

	err := cl.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: name}, &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{})
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

func TestAccountInfoReconciler_ConfiguresOrganization(t *testing.T) {
	r, orgsClient := newReconciler(t, orgAccountInfo(AccountInfoName))

	_, err := r.Reconcile(context.Background(), request(AccountInfoName))
	require.NoError(t, err)

	assert.True(t, wacExists(t, orgsClient, "acme"))
}

func TestAccountInfoReconciler_Skips(t *testing.T) {
	account := orgAccountInfo(AccountInfoName)
	account.Spec.Account = pmcorev1alpha1.AccountLocation{Name: "team", Type: pmcorev1alpha1.AccountTypeAccount}
	account.Spec.ParentAccount = &pmcorev1alpha1.AccountLocation{Name: "acme"}

	noOIDC := orgAccountInfo(AccountInfoName)
	noOIDC.Spec.OIDC = nil

	cases := map[string]struct {
		objs []ctrlruntimeclient.Object
		name string
	}{
		"AccountInfo of another name":   {[]ctrlruntimeclient.Object{orgAccountInfo("other")}, "other"},
		"AccountInfo is gone":           {nil, AccountInfoName},
		"account below an organization": {[]ctrlruntimeclient.Object{account}, AccountInfoName},
		"no OIDC information published": {[]ctrlruntimeclient.Object{noOIDC}, AccountInfoName},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r, orgsClient := newReconciler(t, tc.objs...)

			_, err := r.Reconcile(context.Background(), request(tc.name))
			require.NoError(t, err)

			assert.False(t, wacExists(t, orgsClient, "acme"))
			assert.False(t, wacExists(t, orgsClient, "team"))
		})
	}
}

func TestAccountInfoReconciler_Errors(t *testing.T) {
	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)

	t.Run("cluster not engaged", func(t *testing.T) {
		mgr := mocks.NewMockManager(t)
		mgr.EXPECT().GetCluster(mock.Anything, testCluster).Return(nil, errors.New("boom"))
		r := NewAccountInfoReconciler(log, mgr, mocks.NewMockKCPClientGetter(t), config.NewConfig())

		_, err := r.Reconcile(context.Background(), request(AccountInfoName))
		require.ErrorContains(t, err, "boom")
	})

	t.Run("root:orgs not reachable", func(t *testing.T) {
		cluster := mocks.NewMockCluster(t)
		cluster.EXPECT().GetClient().Return(fakeClient(orgAccountInfo(AccountInfoName)))
		mgr := mocks.NewMockManager(t)
		mgr.EXPECT().GetCluster(mock.Anything, testCluster).Return(cluster, nil)
		clientGetter := mocks.NewMockKCPClientGetter(t)
		clientGetter.EXPECT().NewClientForLogicalCluster(mock.Anything, config.OrgsClusterPath).Return(nil, errors.New("boom"))
		r := NewAccountInfoReconciler(log, mgr, clientGetter, config.NewConfig())

		_, err := r.Reconcile(context.Background(), request(AccountInfoName))
		require.ErrorContains(t, err, "boom")
	})
}
