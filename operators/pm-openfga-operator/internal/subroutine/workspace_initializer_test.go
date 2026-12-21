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

package subroutine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine/mocks"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

func TestWorkspaceInitializer_TerminateDeletesStoreAndWaitsForFinalizers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sub, cl := newWorkspaceInitializerTerminateSubroutine(t,
		orgStore(orgTerminateTestOrg, "core.platform-mesh.io/fga-store"),
	)

	result, err := sub.Terminate(ctx, logicalClusterForOrg(orgTerminateTestOrg))

	require.NoError(t, err)
	assert.True(t, result.IsStopWithRequeue())
	assert.Equal(t, orgResourceDeleteRequeue, result.Requeue())

	var store pmopenfgav1alpha1.Store
	requireDeleting(t, cl, &store, orgTerminateTestOrg)
}

func TestWorkspaceInitializer_TerminateReturnsOKWhenStoreIsGone(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	sub, _ := newWorkspaceInitializerTerminateSubroutine(t)

	result, err := sub.Terminate(ctx, logicalClusterForOrg(orgTerminateTestOrg))

	require.NoError(t, err)
	assert.Equal(t, subroutines.OK(), result)
}

func TestWorkspaceInitializer_TerminateRequiresWorkspaceName(t *testing.T) {
	t.Parallel()

	sub := &workspaceInitializer{kcpClientGetter: mocks.NewMockKCPClientGetter(t)}

	result, err := sub.Terminate(context.Background(), &kcpcorev1alpha1.LogicalCluster{})

	require.Error(t, err)
	assert.Equal(t, subroutines.OK(), result)
}

func TestWorkspaceInitializer_InitializeWaitsForAccountInfo(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		getErr  error
		wantErr bool
	}{
		"missing AccountInfo requeues": {
			getErr: apierrors.NewNotFound(
				schema.GroupResource{Group: "core.platform-mesh.io", Resource: "accountinfos"},
				"account",
			),
		},
		// A no-match error is what an unbound workspace answers; it is not a reconcile failure.
		"unbound core.platform-mesh.io APIs requeue": {
			getErr: &meta.NoKindMatchError{
				GroupKind:        schema.GroupKind{Group: "core.platform-mesh.io", Kind: "AccountInfo"},
				SearchedVersions: []string{"v1alpha1"},
			},
		},
		"other errors are reported": {
			getErr:  assert.AnError,
			wantErr: true,
		},
	}

	for title, cas := range cases {
		t.Run(title, func(t *testing.T) {
			t.Parallel()

			mgr := mocks.NewMockManager(t)
			cluster := mocks.NewMockCluster(t)
			clusterClient := mocks.NewMockClient(t)
			mgr.EXPECT().ClusterFromContext(mock.Anything).Return(cluster, nil)
			cluster.EXPECT().GetClient().Return(clusterClient)
			clusterClient.EXPECT().Get(mock.Anything, mock.Anything, mock.Anything).Return(cas.getErr)

			sub := &workspaceInitializer{
				mgr:             mgr,
				kcpClientGetter: mocks.NewMockKCPClientGetter(t),
			}

			result, err := sub.Initialize(context.Background(), logicalClusterForOrg(orgTerminateTestOrg))

			if cas.wantErr {
				require.Error(t, err)
				assert.Equal(t, subroutines.OK(), result)
				return
			}

			require.NoError(t, err)
			assert.True(t, result.IsStopWithRequeue(), "the chain must wait for AccountInfo instead of failing")
			assert.Equal(t, 5*time.Second, result.Requeue())
		})
	}
}

func TestWorkspaceInitializerPreservesStoreTuplesAndPublishesID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	lc := logicalClusterForOrg(orgTerminateTestOrg)
	info := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
	permission := pmopenfgav1alpha1.Tuple{User: "user:alice@example.org", Relation: "assignee", Object: "role:other"}
	store := &pmopenfgav1alpha1.Store{
		ObjectMeta: metav1.ObjectMeta{Name: generateStoreName(lc)},
		Spec:       pmopenfgav1alpha1.StoreSpec{Tuples: []pmopenfgav1alpha1.Tuple{permission}},
		Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "store-id"},
	}
	scheme := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	require.NoError(t, pmopenfgav1alpha1.AddToScheme(scheme))
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(info, store).WithStatusSubresource(store).Build()
	cluster := mocks.NewMockCluster(t)
	cluster.EXPECT().GetClient().Return(cl)
	mgr := mocks.NewMockManager(t)
	mgr.EXPECT().ClusterFromContext(ctx).Return(cluster, nil)
	getter := mocks.NewMockKCPClientGetter(t)
	getter.EXPECT().NewClientForLogicalCluster(ctx, config.OrgsClusterPath).Return(cl, nil)
	sub := &workspaceInitializer{mgr: mgr, kcpClientGetter: getter}

	result, err := sub.Initialize(ctx, lc)
	require.NoError(t, err)
	require.Equal(t, subroutines.OK(), result)
	require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(info), info))
	require.Equal(t, "store-id", info.Spec.FGA.Store.Id)
	require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(store), store))
	require.Equal(t, []pmopenfgav1alpha1.Tuple{permission}, store.Spec.Tuples)
}

func newWorkspaceInitializerTerminateSubroutine(t *testing.T, objs ...ctrlruntimeclient.Object) (*workspaceInitializer, ctrlruntimeclient.Client) {
	t.Helper()

	cl := newOrgResourceFakeClient(t, objs...)
	clientGetter := mocks.NewMockKCPClientGetter(t)
	clientGetter.EXPECT().NewClientForLogicalCluster(context.Background(), config.OrgsClusterPath).Return(cl, nil).Once()

	return &workspaceInitializer{kcpClientGetter: clientGetter}, cl
}

func TestReadyWorkspaceMembershipRemovesOnlyOwnedTuples(t *testing.T) {
	lc := logicalClusterForOrg(orgTerminateTestOrg)
	lc.Spec.Owner = &kcpcorev1alpha1.LogicalClusterOwner{Cluster: "orgs-id", Name: orgTerminateTestOrg}
	owned := authenticatedMembershipTuples(lc)
	other := pmopenfgav1alpha1.Tuple{User: "user:someone", Relation: "assignee", Object: "role:other"}
	store := orgStore(generateStoreName(lc))
	store.Spec.Tuples = append([]pmopenfgav1alpha1.Tuple{other}, owned...)
	c := newOrgResourceFakeClient(t, store)
	getter := mocks.NewMockKCPClientGetter(t)
	getter.EXPECT().NewClientForLogicalCluster(t.Context(), config.OrgsClusterPath).Return(c, nil)
	reconciler := &WorkspaceMembership{ClientGetter: getter}
	_, err := reconciler.Process(t.Context(), lc)
	require.NoError(t, err)
	require.NoError(t, c.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(store), store))
	require.Equal(t, []pmopenfgav1alpha1.Tuple{other}, store.Spec.Tuples)
	reconciler.Enabled = true
	_, err = reconciler.Process(t.Context(), lc)
	require.NoError(t, err)
	require.NoError(t, c.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(store), store))
	require.ElementsMatch(t, append([]pmopenfgav1alpha1.Tuple{other}, owned...), store.Spec.Tuples)
}
