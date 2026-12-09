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

package provider

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// newWorkspaceReconciler returns a workspaceReconciler whose root:providers is providers.
func newWorkspaceReconciler(providers ctrlruntimeclient.Client) *workspaceReconciler {
	return &workspaceReconciler{
		kcpAdminClient:  fakeKCP{DefaultProvidersWorkspace.String(): providers},
		providersWsPath: DefaultProvidersWorkspace,
	}
}

func TestWorkspaceReconcilerCreatesWorkspaceAndWaits(t *testing.T) {
	providers := newFakeClient(t)
	provider := newProvider()

	res, err := newWorkspaceReconciler(providers).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true, requeueAfter: pollInterval}, res)
	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, providers.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testWorkspace}, ws))
	require.NotNil(t, ws.Spec.Type)
	assert.Equal(t, kcptenancyv1alpha1.WorkspaceTypeReference{Name: "provider", Path: "root"}, *ws.Spec.Type)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderWorkspaceProvisioningReason)
	c := apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionWorkspaceReady)
	assert.Equal(t, "Workspace "+testWorkspacePath+" is Scheduling", c.Message)
}

func TestWorkspaceReconcilerGoesOnWhenWorkspaceIsReady(t *testing.T) {
	providers := newFakeClient(t, &kcptenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: testWorkspace},
		Status:     kcptenancyv1alpha1.WorkspaceStatus{Phase: kcpcorev1alpha1.LogicalClusterPhaseReady},
	})
	provider := newProvider()

	res, err := newWorkspaceReconciler(providers).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderReadyReason)
}

func TestWorkspaceReconcilerFailsToCreateWorkspace(t *testing.T) {
	providers := fake.NewClientBuilder().WithScheme(testScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
			return errors.New("boom")
		},
	}).Build()
	provider := newProvider()

	_, err := newWorkspaceReconciler(providers).reconcile(testContext(), nil, provider)

	assert.ErrorContains(t, err, "boom")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderWorkspaceFailedReason)
}

func TestWorkspaceReconcilerDeletesWorkspace(t *testing.T) {
	providers := newFakeClient(t, &kcptenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: testWorkspace}})
	provider := newProvider()
	provider.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	res, err := newWorkspaceReconciler(providers).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true, requeueAfter: pollInterval}, res, "waits for the workspace to be gone")
	err = providers.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testWorkspace}, &kcptenancyv1alpha1.Workspace{})
	assert.True(t, apierrors.IsNotFound(err), "the workspace is deleted, got %v", err)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason)
}

func TestWorkspaceReconcilerGoesOnWhenWorkspaceIsGone(t *testing.T) {
	provider := newProvider()
	provider.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	res, err := newWorkspaceReconciler(newFakeClient(t)).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
}
