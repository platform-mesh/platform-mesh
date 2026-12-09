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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"

	"github.com/kcp-dev/logicalcluster/v3"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// Shared by the tests of the reconcilers, see provider_reconcile_<step>_test.go.

const (
	testCluster        = "user1"
	testProvider       = "p1"
	testWorkspace      = testProvider + "-" + testCluster
	testWorkspacePath  = "root:providers:" + testWorkspace
	testProviderLC     = "providerlc"
	testServerURL      = "https://kcp.example.com"
	testCA             = "ca-data"
	testTokenLifetime  = time.Hour
	testKubeconfigName = testProvider + "-provider-kubeconfig"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(pmprovidersv1alpha1.AddToScheme(s))
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(s))
	return s
}

func newFakeClient(t *testing.T, objs ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).Build()
}

// fakeKCP is an mcclient.ClusterClient over one fake client per workspace path.
type fakeKCP map[string]ctrlruntimeclient.Client

func (f fakeKCP) Cluster(path logicalcluster.Path) ctrlruntimeclient.Client {
	cl, ok := f[path.String()]
	if !ok {
		panic(fmt.Sprintf("no fake client for %s", path))
	}
	return cl
}

// testContext carries the logical cluster of the user's workspace, as Reconcile sets it.
func testContext() context.Context {
	return mccontext.WithCluster(context.Background(), testCluster)
}

func newProvider() *pmprovidersv1alpha1.Provider {
	return &pmprovidersv1alpha1.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       testProvider,
			Generation: 3,
			Finalizers: []string{finalizer},
		},
	}
}

func requireCondition(t *testing.T, provider *pmprovidersv1alpha1.Provider, condType string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	c := apimeta.FindStatusCondition(provider.Status.Conditions, condType)
	require.NotNil(t, c, "condition %s", condType)
	assert.Equal(t, status, c.Status, "condition %s: %s", condType, c.Message)
	assert.Equal(t, reason, c.Reason, "condition %s: %s", condType, c.Message)
	assert.Equal(t, provider.Generation, c.ObservedGeneration, "condition %s", condType)
}

// stubReconciler records its name in calls and returns res and err.
type stubReconciler struct {
	name  string
	calls *[]string
	res   result
	err   error
}

func (s *stubReconciler) reconcile(context.Context, ctrlruntimeclient.Client, *pmprovidersv1alpha1.Provider) (result, error) {
	*s.calls = append(*s.calls, s.name)
	return s.res, s.err
}

// stubController runs stubs, which record their calls in calls.
func stubController(calls *[]string, stubs ...*stubReconciler) *Controller {
	c := &Controller{}
	for _, s := range stubs {
		s.calls = calls
		c.reconcilers = append(c.reconcilers, s)
	}
	return c
}

func TestNewReconcilersOrder(t *testing.T) {
	reconcilers := newReconcilers(fakeKCP{}, Options{}, nil, nil)
	require.Len(t, reconcilers, 4)
	assert.IsType(t, &finalizerReconciler{}, reconcilers[0])
	assert.IsType(t, &workspaceReconciler{}, reconcilers[1])
	assert.IsType(t, &serviceAccountReconciler{}, reconcilers[2])
	assert.IsType(t, &kubeconfigReconciler{}, reconcilers[3])
}

func TestReconcileRunsAllReconcilersInOrder(t *testing.T) {
	var calls []string
	c := stubController(&calls, &stubReconciler{name: "a"}, &stubReconciler{name: "b"}, &stubReconciler{name: "c"})
	provider := newProvider()

	res, err := c.reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{"a", "b", "c"}, calls)
	assert.Zero(t, res.RequeueAfter)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason)
}

func TestReconcileStopsWhenAReconcilerStops(t *testing.T) {
	var calls []string
	c := stubController(&calls,
		&stubReconciler{name: "a"},
		&stubReconciler{name: "b", res: result{stop: true, requeueAfter: pollInterval}},
		&stubReconciler{name: "c"},
	)
	provider := newProvider()

	res, err := c.reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{"a", "b"}, calls)
	assert.Equal(t, pollInterval, res.RequeueAfter)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason)
}

func TestReconcileStopsWhenAReconcilerFails(t *testing.T) {
	var calls []string
	boom := errors.New("boom")
	c := stubController(&calls,
		&stubReconciler{name: "a"},
		&stubReconciler{name: "b", err: boom},
		&stubReconciler{name: "c"},
	)
	provider := newProvider()

	_, err := c.reconcile(testContext(), nil, provider)

	assert.ErrorIs(t, err, boom)
	assert.Equal(t, []string{"a", "b"}, calls)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason)
}

func TestReconcileRunsInReverseOnDeletion(t *testing.T) {
	var calls []string
	c := stubController(&calls, &stubReconciler{name: "a"}, &stubReconciler{name: "b"}, &stubReconciler{name: "c"})
	provider := newProvider()
	provider.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	_, err := c.reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{"c", "b", "a"}, calls)
	assert.Equal(t, "a", c.reconcilers[0].(*stubReconciler).name, "the order of the controller is kept")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason)
}

func TestReconcileRequeuesAtTheEarliest(t *testing.T) {
	var calls []string
	c := stubController(&calls,
		&stubReconciler{name: "a", res: result{requeueAfter: time.Minute}},
		&stubReconciler{name: "b", res: result{requeueAfter: 10 * time.Second}},
		&stubReconciler{name: "c"},
	)

	res, err := c.reconcile(testContext(), nil, newProvider())
	require.NoError(t, err)

	assert.Equal(t, 10*time.Second, res.RequeueAfter)
}

func TestEarliest(t *testing.T) {
	assert.Equal(t, time.Duration(0), earliest(0, 0))
	assert.Equal(t, time.Second, earliest(0, time.Second))
	assert.Equal(t, time.Second, earliest(time.Second, 0))
	assert.Equal(t, time.Second, earliest(time.Minute, time.Second))
}
