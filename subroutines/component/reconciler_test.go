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

package component_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/component"
)

var gvk = schema.GroupVersionKind{Group: "test.io", Version: "v1alpha1", Kind: "Thing"}

type thing struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            struct {
		Conditions []metav1.Condition `json:"conditions,omitempty"`
	} `json:"status,omitempty"`
}

func (t *thing) DeepCopyObject() runtime.Object {
	cp := *t
	t.ObjectMeta.DeepCopyInto(&cp.ObjectMeta)
	cp.Status.Conditions = append([]metav1.Condition(nil), t.Status.Conditions...)
	return &cp
}
func (t *thing) GetConditions() []metav1.Condition  { return t.Status.Conditions }
func (t *thing) SetConditions(c []metav1.Condition) { t.Status.Conditions = c }

type fakeManager struct {
	mcmanager.Manager
	cl ctrlruntimeclient.Client
}

func (f *fakeManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return &fakeCluster{cl: f.cl}, nil
}

type fakeCluster struct {
	cluster.Cluster
	cl ctrlruntimeclient.Client
}

func (f *fakeCluster) GetClient() ctrlruntimeclient.Client { return f.cl }

// sub records the clusters it ran in, in order, into calls.
type sub struct {
	name      string
	calls     *[]string
	process   subroutines.Result
	processEr error
	terminate subroutines.Result
}

func (s *sub) GetName() string { return s.name }
func (s *sub) Process(ctx context.Context, _ ctrlruntimeclient.Object) (subroutines.Result, error) {
	c, _ := mccontext.ClusterFrom(ctx)
	*s.calls = append(*s.calls, "process "+s.name+" in "+string(c))
	return s.process, s.processEr
}
func (s *sub) Terminate(context.Context, ctrlruntimeclient.Object) (subroutines.Result, error) {
	*s.calls = append(*s.calls, "terminate "+s.name)
	return s.terminate, nil
}

const (
	finalizer = "test.io/component"
	condition = "ComponentReady"
)

func setup(t *testing.T, ready bool, subs ...subroutines.Subroutine) (*component.Reconciler, ctrlruntimeclient.Client) {
	t.Helper()
	s := runtime.NewScheme()
	s.AddKnownTypeWithName(gvk, &thing{})
	metav1.AddToGroupVersion(s, gvk.GroupVersion())
	obj := &thing{TypeMeta: metav1.TypeMeta{APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind}, ObjectMeta: metav1.ObjectMeta{Name: "a", Generation: 1}}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(obj).WithStatusSubresource(obj).Build()
	rec := component.New(&fakeManager{cl: cl}, component.Options{
		Finalizer:     finalizer,
		ConditionType: condition,
		NewObject:     func() component.Object { return &thing{} },
		Applies:       func(component.Object) bool { return true },
		Target: func(context.Context, ctrlruntimeclient.Client, multicluster.ClusterName, component.Object) (component.Target, error) {
			return component.Target{Object: &thing{}, Cluster: "workspace", Ready: ready, Reason: "not yet"}, nil
		},
		Subroutines: subs,
	})
	return rec, cl
}

func reconcileOnce(t *testing.T, rec *component.Reconciler) (reconcile.Result, error) {
	t.Helper()
	return rec.Reconcile(t.Context(), mcreconcile.Request{Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "a"}}, ClusterName: "parent"})
}

func get(t *testing.T, cl ctrlruntimeclient.Client) *thing {
	t.Helper()
	obj := &thing{}
	require.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: "a"}, obj))
	return obj
}

func TestReconcile(t *testing.T) {
	t.Run("waits for the target", func(t *testing.T) {
		var calls []string
		rec, cl := setup(t, false, &sub{name: "one", calls: &calls})
		res, err := reconcileOnce(t, rec)
		require.NoError(t, err)
		assert.Positive(t, res.RequeueAfter)
		obj := get(t, cl)
		assert.Contains(t, obj.Finalizers, finalizer)
		c := meta.FindStatusCondition(obj.Status.Conditions, condition)
		require.NotNil(t, c)
		assert.Equal(t, metav1.ConditionFalse, c.Status)
		assert.Equal(t, "Waiting", c.Reason)
		assert.Empty(t, calls)
	})

	t.Run("runs the subroutines in the target's cluster and reports", func(t *testing.T) {
		var calls []string
		rec, cl := setup(t, true, &sub{name: "one", calls: &calls}, &sub{name: "two", calls: &calls})
		_, err := reconcileOnce(t, rec)
		require.NoError(t, err)
		assert.Equal(t, []string{"process one in workspace", "process two in workspace"}, calls)
		assert.True(t, meta.IsStatusConditionTrue(get(t, cl).Status.Conditions, condition))
	})

	t.Run("reports a subroutine that is not done", func(t *testing.T) {
		var calls []string
		rec, cl := setup(t, true, &sub{name: "one", calls: &calls, process: subroutines.StopWithRequeue(0, "store id is empty")}, &sub{name: "two", calls: &calls})
		_, err := reconcileOnce(t, rec)
		require.NoError(t, err)
		assert.Equal(t, []string{"process one in workspace"}, calls)
		c := meta.FindStatusCondition(get(t, cl).Status.Conditions, condition)
		assert.Equal(t, "Progressing", c.Reason)
		assert.Equal(t, "one: store id is empty", c.Message)
	})

	t.Run("reports an error", func(t *testing.T) {
		var calls []string
		rec, cl := setup(t, true, &sub{name: "one", calls: &calls, processEr: errors.New("boom")})
		_, err := reconcileOnce(t, rec)
		require.Error(t, err)
		c := meta.FindStatusCondition(get(t, cl).Status.Conditions, condition)
		assert.Equal(t, "Error", c.Reason)
	})

	t.Run("terminates in reverse order, then lets go", func(t *testing.T) {
		var calls []string
		rec, cl := setup(t, true, &sub{name: "one", calls: &calls}, &sub{name: "two", calls: &calls})
		_, err := reconcileOnce(t, rec)
		require.NoError(t, err)
		require.NoError(t, cl.Delete(t.Context(), get(t, cl)))
		calls = nil
		_, err = reconcileOnce(t, rec)
		require.NoError(t, err)
		assert.Equal(t, []string{"terminate two", "terminate one"}, calls)
		err = cl.Get(t.Context(), types.NamespacedName{Name: "a"}, &thing{})
		assert.True(t, ctrlruntimeclient.IgnoreNotFound(err) == nil, "the object is gone once the finalizer is")
	})

	t.Run("holds the finalizer until termination is done", func(t *testing.T) {
		var calls []string
		rec, cl := setup(t, true, &sub{name: "one", calls: &calls, terminate: subroutines.StopWithRequeue(0, "waiting")})
		_, err := reconcileOnce(t, rec)
		require.NoError(t, err)
		require.NoError(t, cl.Delete(t.Context(), get(t, cl)))
		res, err := reconcileOnce(t, rec)
		require.NoError(t, err)
		assert.Positive(t, res.RequeueAfter)
		assert.Contains(t, get(t, cl).Finalizers, finalizer)
	})
}
