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

package connection

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/provider-operator/pkg/config"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// stubReconciler records its name in calls and returns res and err.
type stubReconciler struct {
	name  string
	calls *[]string
	res   result
	err   error
}

func (s *stubReconciler) reconcile(context.Context, ctrlruntimeclient.Client, *pmprovidersv1alpha1.Connection) (result, error) {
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
	reconcilers := newReconcilers(nil, &config.ConnectionConfig{}, nil)
	require.Len(t, reconcilers, 5)
	assert.IsType(t, &finalizerReconciler{}, reconcilers[0])
	assert.IsType(t, &validateReconciler{}, reconcilers[1])
	assert.IsType(t, &saTokenReconciler{}, reconcilers[2])
	assert.IsType(t, &renewalCheckReconciler{}, reconcilers[3])
	assert.IsType(t, &deliveryReconciler{}, reconcilers[4])
}

func TestReconcileRunsAllReconcilersInOrder(t *testing.T) {
	var calls []string
	c := stubController(&calls, &stubReconciler{name: "a"}, &stubReconciler{name: "b"}, &stubReconciler{name: "c"})

	res, err := c.reconcile(testCtx(t), nil, newFixture(t, "https://provider.example").conn)
	require.NoError(t, err)

	assert.Equal(t, []string{"a", "b", "c"}, calls)
	assert.Zero(t, res.RequeueAfter)
}

func TestReconcileStopsWhenAReconcilerStops(t *testing.T) {
	var calls []string
	c := stubController(&calls,
		&stubReconciler{name: "a"},
		&stubReconciler{name: "b", res: result{stop: true, requeueAfter: retryRejected}},
		&stubReconciler{name: "c"},
	)

	res, err := c.reconcile(testCtx(t), nil, newFixture(t, "https://provider.example").conn)
	require.NoError(t, err)

	assert.Equal(t, []string{"a", "b"}, calls)
	assert.Equal(t, retryRejected, res.RequeueAfter)
}

func TestReconcileStopsWhenAReconcilerFails(t *testing.T) {
	var calls []string
	boom := errors.New("boom")
	c := stubController(&calls,
		&stubReconciler{name: "a"},
		&stubReconciler{name: "b", err: boom},
		&stubReconciler{name: "c"},
	)

	_, err := c.reconcile(testCtx(t), nil, newFixture(t, "https://provider.example").conn)

	assert.ErrorIs(t, err, boom)
	assert.Equal(t, []string{"a", "b"}, calls)
}

func TestReconcileRunsInReverseOnDeletion(t *testing.T) {
	var calls []string
	c := stubController(&calls, &stubReconciler{name: "a"}, &stubReconciler{name: "b"}, &stubReconciler{name: "c"})
	conn := newFixture(t, "https://provider.example").conn
	conn.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	_, err := c.reconcile(testCtx(t), nil, conn)
	require.NoError(t, err)

	assert.Equal(t, []string{"c", "b", "a"}, calls)
	assert.Equal(t, "a", c.reconcilers[0].(*stubReconciler).name, "the order of the controller is kept")
}

func TestReconcileRequeuesAtTheEarliest(t *testing.T) {
	var calls []string
	c := stubController(&calls,
		&stubReconciler{name: "a", res: result{requeueAfter: time.Minute}},
		&stubReconciler{name: "b", res: result{requeueAfter: 10 * time.Second}},
		&stubReconciler{name: "c"},
	)

	res, err := c.reconcile(testCtx(t), nil, newFixture(t, "https://provider.example").conn)
	require.NoError(t, err)

	assert.Equal(t, 10*time.Second, res.RequeueAfter)
}

func TestEarliest(t *testing.T) {
	assert.Equal(t, time.Duration(0), earliest(0, 0))
	assert.Equal(t, time.Second, earliest(0, time.Second))
	assert.Equal(t, time.Second, earliest(time.Second, 0))
	assert.Equal(t, time.Second, earliest(time.Minute, time.Second))
}
