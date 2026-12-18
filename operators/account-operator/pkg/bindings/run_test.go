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

package bindings

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestOptions_Complete(t *testing.T) {
	t.Parallel()

	o := Options{}
	o.complete()
	assert.Equal(t, Options{SystemWorkspace: "root:platform-mesh-system", TypeWorkspace: "root", Resync: 30 * time.Second}, o)

	o = Options{Resync: -time.Second}
	o.complete()
	assert.Equal(t, DefaultResync, o.Resync)

	set := Options{SystemWorkspace: "root:sys", TypeWorkspace: "root:types", Resync: time.Minute, NormalizeNames: true, MaxConcurrentReconciles: 3}
	o = set
	o.complete()
	assert.Equal(t, set, o)
}

func TestAddToScheme(t *testing.T) {
	t.Parallel()

	s := runtime.NewScheme()
	require.NoError(t, AddToScheme(s))
	for _, obj := range []runtime.Object{
		&pmcorev1alpha1.APIBindingRule{}, &pmcorev1alpha1.APIBindingRuleList{},
		&kcpapisv1alpha2.APIBinding{}, &kcpapisv1alpha2.APIBindingList{}, &kcpapisv1alpha2.APIExport{},
		&kcpcorev1alpha1.LogicalCluster{},
		&kcptenancyv1alpha1.WorkspaceType{},
	} {
		gvks, _, err := s.ObjectKinds(obj)
		require.NoError(t, err)
		assert.NotEmpty(t, gvks)
	}
}

func TestRun_NeedsAConfig(t *testing.T) {
	t.Parallel()
	require.ErrorContains(t, Run(t.Context(), nil, Options{}), "kcp rest config is required")
}

func TestManagerOptions(t *testing.T) {
	t.Parallel()

	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "base")
	scheme := testScheme(t)
	leCfg := &rest.Config{Host: "https://local.invalid"}

	opts := managerOptions(ctx, scheme, Options{LeaderElection: true, LeaderElectionConfig: leCfg}, "lease-id")
	assert.Same(t, scheme, opts.Scheme)
	assert.Equal(t, "0", opts.Metrics.BindAddress, "no metrics server of its own")
	assert.Equal(t, "0", opts.HealthProbeBindAddress, "no probes of its own")
	assert.True(t, opts.LeaderElection)
	assert.Equal(t, "lease-id", opts.LeaderElectionID)
	assert.Same(t, leCfg, opts.LeaderElectionConfig)
	assert.True(t, opts.LeaderElectionReleaseOnCancel)
	assert.Equal(t, "base", opts.BaseContext().Value(key{}))

	assert.False(t, managerOptions(ctx, scheme, Options{}, "lease-id").LeaderElection)
}

func TestRetry(t *testing.T) {
	t.Parallel()

	t.Run("succeeds at once", func(t *testing.T) {
		t.Parallel()
		calls := 0
		got, err := retry(t.Context(), "the thing", func() (string, error) {
			calls++
			return "value", nil
		})
		require.NoError(t, err)
		assert.Equal(t, "value", got)
		assert.Equal(t, 1, calls)
	})

	t.Run("gives up when the context is done", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		// The first attempt fails; the context is done before the next.
		_, err := retry(ctx, "the thing", func() (string, error) {
			cancel()
			return "", errors.New("not yet")
		})
		require.ErrorContains(t, err, "waiting for the thing")
		require.ErrorIs(t, err, context.Canceled)
	})
}

func TestUpdateRuleStatus(t *testing.T) {
	t.Parallel()

	valid := rule("valid", refs(exportA))
	valid.Generation = 3
	invalid := rule("invalid", refs(bootstrapRef))
	invalid.Generation = 5
	wasInvalid := rule("was-invalid", refs(exportB))
	wasInvalid.Status.Conditions = []metav1.Condition{{
		Type: "Valid", Status: metav1.ConditionFalse, Reason: "Invalid", Message: "old", LastTransitionTime: metav1.Now(),
	}}

	cl, rec := newClient(t, &valid, &invalid, &wasInvalid)
	// The export of valid exists, that of was-invalid does not.
	withA, _ := newClient(t, &kcpapisv1alpha2.APIExport{ObjectMeta: metav1.ObjectMeta{Name: exportA.Name}})
	withoutB, _ := newClient(t)
	p, _ := newTestPlatform(t, map[string]ctrlruntimeclient.Client{testSystem: cl, exportA.Path: withA, exportB.Path: withoutB})

	require.NoError(t, updateRuleStatus(t.Context(), p))
	assert.Equal(t, []string{"status-patch invalid", "status-patch valid", "status-patch was-invalid"}, rec.take())

	get := func(name string) metav1.Condition {
		r := &pmcorev1alpha1.APIBindingRule{}
		require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, r))
		c := meta.FindStatusCondition(r.Status.Conditions, "Valid")
		require.NotNil(t, c)
		require.Len(t, r.Status.Conditions, 2)
		return *c
	}
	found := func(name string) metav1.Condition {
		r := &pmcorev1alpha1.APIBindingRule{}
		require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, r))
		c := meta.FindStatusCondition(r.Status.Conditions, pmcorev1alpha1.APIBindingRuleExportsFound)
		require.NotNil(t, c)
		return *c
	}
	assert.Equal(t, metav1.ConditionTrue, found("valid").Status)
	assert.Equal(t, int64(3), found("valid").ObservedGeneration)
	missing := found("was-invalid")
	assert.Equal(t, metav1.ConditionFalse, missing.Status)
	assert.Equal(t, "ExportsNotFound", missing.Reason)
	assert.Equal(t, "APIExports that do not exist: root:providers:b:b.example.io", missing.Message)
	c := get("valid")
	assert.Equal(t, metav1.ConditionTrue, c.Status)
	assert.Equal(t, "Valid", c.Reason)
	assert.Empty(t, c.Message)
	assert.Equal(t, int64(3), c.ObservedGeneration)

	c = get("invalid")
	assert.Equal(t, metav1.ConditionFalse, c.Status)
	assert.Equal(t, "Invalid", c.Reason)
	assert.Contains(t, c.Message, "cannot be bound by a rule")
	assert.Equal(t, int64(5), c.ObservedGeneration)

	c = get("was-invalid")
	assert.Equal(t, metav1.ConditionTrue, c.Status)
	assert.Empty(t, c.Message)

	// Nothing changed: nothing is written.
	require.NoError(t, updateRuleStatus(t.Context(), p))
	assert.Empty(t, rec.take())

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")

		r := rule("r", refs(exportA))
		cl, rec := newClient(t, &r)
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "status-patch" {
				return boom
			}
			return nil
		}
		p, _ := newTestPlatform(t, map[string]ctrlruntimeclient.Client{testSystem: cl, exportA.Path: cl})
		require.ErrorIs(t, updateRuleStatus(t.Context(), p), boom)

		rec.listErr = boom
		require.ErrorIs(t, updateRuleStatus(t.Context(), p), boom)

		bad := NewKCPPlatform(&rest.Config{Host: "https://kcp.invalid:not-a-port"}, testScheme(t), testSystem)
		require.Error(t, updateRuleStatus(t.Context(), bad))
	})
}

func TestRunRuleStatus_StopsWithTheContext(t *testing.T) {
	t.Parallel()

	r := rule("r", refs(exportA))
	cl, _ := newClient(t, &r)
	p, _ := newTestPlatform(t, map[string]ctrlruntimeclient.Client{testSystem: cl})

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() { done <- runRuleStatus(ctx, p) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		require.Fail(t, "runRuleStatus did not return")
	}
}
