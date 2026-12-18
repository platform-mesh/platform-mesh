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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	crcluster "sigs.k8s.io/controller-runtime/pkg/cluster"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const testInitializer kcpcorev1alpha1.LogicalClusterInitializer = "root:bindings"

type stubManager struct {
	mcmanager.Manager
	cluster crcluster.Cluster
	err     error
}

func (m *stubManager) GetCluster(context.Context, multicluster.ClusterName) (crcluster.Cluster, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.cluster, nil
}

type stubCluster struct {
	crcluster.Cluster
	client ctrlruntimeclient.Client
}

func (c *stubCluster) GetClient() ctrlruntimeclient.Client    { return c.client }
func (c *stubCluster) GetAPIReader() ctrlruntimeclient.Reader { return c.client }

func managerOf(cl ctrlruntimeclient.Client) *stubManager {
	return &stubManager{cluster: &stubCluster{client: cl}}
}

func request() mcreconcile.Request {
	req := mcreconcile.Request{ClusterName: "cluster-1"}
	req.Name = kcpcorev1alpha1.LogicalClusterName
	return req
}

func logicalCluster(phase kcpcorev1alpha1.LogicalClusterPhaseType, initializers ...kcpcorev1alpha1.LogicalClusterInitializer) *kcpcorev1alpha1.LogicalCluster {
	return &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: kcpcorev1alpha1.LogicalClusterName,
			Annotations: map[string]string{
				kcpcore.LogicalClusterPathAnnotationKey:            testWorkspace,
				kcptenancyv1alpha1.LogicalClusterTypeAnnotationKey: "root:org",
			},
		},
		Status: kcpcorev1alpha1.LogicalClusterStatus{Phase: phase, Initializers: initializers},
	}
}

func getLogicalCluster(t *testing.T, cl ctrlruntimeclient.Client) *kcpcorev1alpha1.LogicalCluster {
	t.Helper()
	lc := &kcpcorev1alpha1.LogicalCluster{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, lc))
	return lc
}

func TestWorkspaceOf(t *testing.T) {
	t.Parallel()

	p := newPlatform()
	p.types["root:org"] = []string{"root:org", "root:bindings"}

	ws, err := workspaceOf(t.Context(), p, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady))
	require.NoError(t, err)
	assert.Equal(t, Workspace{Path: testWorkspace, Type: "root:org", Types: []string{"root:org", "root:bindings"}}, ws)

	// Without a type nothing is asked of the platform.
	p.typesErr = errors.New("boom")
	ws, err = workspaceOf(t.Context(), p, &kcpcorev1alpha1.LogicalCluster{})
	require.NoError(t, err)
	assert.Equal(t, Workspace{}, ws)

	_, err = workspaceOf(t.Context(), p, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady))
	require.ErrorContains(t, err, "boom")
}

func TestInitializerReconciler(t *testing.T) {
	t.Parallel()

	// The LogicalCluster and the APIBindings are served by one fake client
	// here; in kcp the first comes from the virtual workspace of the
	// initializer and the others from the workspace itself.
	newReconciler := func(cl ctrlruntimeclient.Client, p Platform) *InitializerReconciler {
		return &InitializerReconciler{
			mgr: managerOf(cl), engine: newEngine(p, false), initializer: testInitializer,
			workspace: func(cluster string) (ctrlruntimeclient.Client, error) {
				if cluster != "cluster-1" {
					return nil, errors.New("unexpected cluster " + cluster)
				}
				return cl, nil
			},
		}
	}
	requiredA := func() *fakePlatform {
		return newPlatform(rule("r", refs(exportA), required()), rule("o", refs(exportB))).addExport(exportA).addExport(exportB)
	}

	t.Run("the cluster cannot be reached", func(t *testing.T) {
		t.Parallel()
		r := &InitializerReconciler{mgr: &stubManager{err: errors.New("boom")}, engine: newEngine(newPlatform(), false), initializer: testInitializer}
		_, err := r.Reconcile(t.Context(), request())
		require.ErrorContains(t, err, "getting cluster cluster-1: boom")
	})

	t.Run("no LogicalCluster", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t)
		res, err := newReconciler(cl, requiredA()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("the initializer is absent", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, "root:other"))
		res, err := newReconciler(cl, requiredA()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Empty(t, rec.take())
		assert.Empty(t, bindingNames(t, cl))
	})

	t.Run("the workspace is being deleted", func(t *testing.T) {
		t.Parallel()
		lc := logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer)
		now := metav1.Now()
		lc.DeletionTimestamp = &now
		lc.Finalizers = []string{testFinalizer}
		cl, rec := newClient(t, lc)
		res, err := newReconciler(cl, requiredA()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("waits for the default APIBindings of kcp", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing,
			kcptenancyv1alpha1.WorkspaceAPIBindingsInitializer, testInitializer))
		res, err := newReconciler(cl, requiredA()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, res)
		assert.Empty(t, rec.take())
		assert.Empty(t, bindingNames(t, cl))
	})

	t.Run("holds the workspace until the required bindings are bound", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, "root:other", testInitializer, "root:last"))
		r := newReconciler(cl, requiredA())

		// Creates the bindings.
		res, err := r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, res)
		assert.Equal(t, []string{"create a.example.io", "create b.example.io", "create bindings.core.platform-mesh.io"}, rec.take())
		assert.Contains(t, getLogicalCluster(t, cl).Status.Initializers, testInitializer)

		// They are there, not bound.
		res, err = r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, res)
		assert.Empty(t, rec.take())
		assert.Contains(t, getLogicalCluster(t, cl).Status.Initializers, testInitializer)

		// The required ones are bound, the optional one is not: that is enough.
		for _, name := range []string{bootstrapRef.Name, exportA.Name} {
			b := getBinding(t, cl, name)
			b.Status.Phase = kcpapisv1alpha2.APIBindingPhaseBound
			require.NoError(t, cl.Update(t.Context(), b))
		}
		rec.take()

		res, err = r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Equal(t, []string{"status-patch cluster"}, rec.take())
		assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{"root:other", "root:last"}, getLogicalCluster(t, cl).Status.Initializers)

		// Nothing left to do.
		res, err = r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("holds the workspace while a required export is missing", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer), boundBootstrap())
		// Export A does not exist.
		r := newReconciler(cl, newPlatform(rule("r", refs(exportA), required())))

		res, err := r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, res)
		assert.Empty(t, rec.take())
		assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{testInitializer}, getLogicalCluster(t, cl).Status.Initializers)
	})

	t.Run("holds the workspace while a binding is handed over", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer),
			boundBootstrap(),
			binding(exportA.Name, exportA, managed(), ruled("r"), bound()),
			binding(legacyA, exportA, bound(), beingDeleted()),
		)
		r := newReconciler(cl, newPlatform(rule("r", refs(exportA), required())).addExport(exportA))

		res, err := r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, res, "required bindings are bound, but the sync is not settled")
		assert.Empty(t, rec.take())
	})

	t.Run("rules that select on labels apply once the workspace is enrolled", func(t *testing.T) {
		t.Parallel()
		labelled := rule("labelled", refs(exportA), required(), selecting(pmcorev1alpha1.WorkspaceSelectorTerm{LabelSelector: &metav1.LabelSelector{}}))
		p := func() *fakePlatform { return newPlatform(labelled).addExport(exportA) }

		// Not enrolled: there are no labels to select on.
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer))
		_, err := newReconciler(cl, p()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, []string{"create bindings.core.platform-mesh.io"}, rec.take())

		cl, rec = newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer), boundBootstrap())
		res, err := newReconciler(cl, p()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: time.Second}, res)
		assert.Equal(t, []string{"create a.example.io"}, rec.take())
		assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{testInitializer}, getLogicalCluster(t, cl).Status.Initializers)
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")

		p := newPlatform()
		p.typesErr = boom
		cl, _ := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer))
		_, err := newReconciler(cl, p).Reconcile(t.Context(), request())
		require.ErrorIs(t, err, boom, "reading the types")

		p = newPlatform()
		p.rulesErr = boom
		_, err = newReconciler(cl, p).Reconcile(t.Context(), request())
		require.ErrorIs(t, err, boom, "syncing")

		r := newReconciler(cl, newPlatform())
		r.workspace = func(string) (ctrlruntimeclient.Client, error) { return nil, boom }
		_, err = r.Reconcile(t.Context(), request())
		require.ErrorIs(t, err, boom, "reaching the workspace")

		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseInitializing, testInitializer), boundBootstrap())
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "status-patch" {
				return boom
			}
			return nil
		}
		_, err = newReconciler(cl, newPlatform()).Reconcile(t.Context(), request())
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "removing initializer root:bindings")
	})
}

func TestWorkspaceReconciler(t *testing.T) {
	t.Parallel()

	const resync = 42 * time.Second
	newReconciler := func(cl ctrlruntimeclient.Client, p Platform) *WorkspaceReconciler {
		return &WorkspaceReconciler{mgr: managerOf(cl), engine: newEngine(p, false), resync: resync}
	}
	t.Run("the cluster cannot be reached", func(t *testing.T) {
		t.Parallel()
		r := &WorkspaceReconciler{mgr: &stubManager{err: errors.New("boom")}, engine: newEngine(newPlatform(), false)}
		_, err := r.Reconcile(t.Context(), request())
		require.ErrorContains(t, err, "getting cluster cluster-1: boom")
	})

	t.Run("no LogicalCluster", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t)
		res, err := newReconciler(cl, newPlatform()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("the workspace is being deleted", func(t *testing.T) {
		t.Parallel()
		lc := logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady)
		now := metav1.Now()
		lc.DeletionTimestamp = &now
		lc.Finalizers = []string{testFinalizer}
		cl, rec := newClient(t, lc)
		res, err := newReconciler(cl, newPlatform()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("skips a workspace that is not Ready", func(t *testing.T) {
		t.Parallel()
		for _, phase := range []kcpcorev1alpha1.LogicalClusterPhaseType{
			"", kcpcorev1alpha1.LogicalClusterPhaseScheduling, kcpcorev1alpha1.LogicalClusterPhaseInitializing, kcpcorev1alpha1.LogicalClusterPhaseUnavailable,
		} {
			cl, rec := newClient(t, logicalCluster(phase, testInitializer))
			res, err := newReconciler(cl, newPlatform()).Reconcile(t.Context(), request())
			require.NoError(t, err)
			assert.Equal(t, ctrl.Result{RequeueAfter: 2 * time.Second}, res)
			assert.Empty(t, rec.take())
			assert.Empty(t, bindingNames(t, cl))
		}
	})

	t.Run("syncs the bindings and writes nothing when nothing changed", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA), required()), rule("o", refs(exportB))).addExport(exportA).addExport(exportB)
		stale := pmcorev1alpha1.ExportReference{Name: "stale.example.io", Path: "root:providers:gone"}
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady), binding(stale.Name, stale, managed(), bound()))
		r := newReconciler(cl, p)

		res, err := r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: 2 * time.Second}, res)
		assert.Equal(t, []string{
			"create a.example.io", "create b.example.io", "create bindings.core.platform-mesh.io", "patch stale.example.io",
		}, rec.take())
		assert.Equal(t, "r", getBinding(t, cl, exportA.Name).Annotations[pmcorev1alpha1.BindingRulesAnnotation])
		assert.Equal(t, "o", getBinding(t, cl, exportB.Name).Annotations[pmcorev1alpha1.BindingRulesAnnotation])
		assert.Empty(t, getBinding(t, cl, bootstrapRef.Name).Annotations)
		assert.Equal(t, map[string]string{pmcorev1alpha1.StaleBindingAnnotation: "true"}, getBinding(t, cl, stale.Name).Annotations)

		// The required bindings bind, the optional one does not: nothing is
		// in flight, the workspace is looked at again with the resync.
		for _, name := range []string{bootstrapRef.Name, exportA.Name} {
			b := getBinding(t, cl, name)
			b.Status.Phase = kcpapisv1alpha2.APIBindingPhaseBound
			require.NoError(t, cl.Update(t.Context(), b))
		}
		rec.take()
		res, err = r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: resync}, res)
		assert.Empty(t, rec.take())

		// Everything binds, nothing changed: nothing is written.
		bindAll(t, cl, rec)
		res, err = r.Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: resync}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("rules select on the labels of the APIBinding that enrols the workspace", func(t *testing.T) {
		t.Parallel()
		gold := rule("gold", refs(exportA), selecting(pmcorev1alpha1.WorkspaceSelectorTerm{
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "gold"}},
		}))
		anyLabels := rule("any", refs(exportB), selecting(pmcorev1alpha1.WorkspaceSelectorTerm{LabelSelector: &metav1.LabelSelector{}}))
		p := func() *fakePlatform { return newPlatform(gold, anyLabels).addExport(exportA).addExport(exportB) }

		labelled := boundBootstrap()
		labelled.Labels["tier"] = "gold"
		cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady), labelled)
		_, err := newReconciler(cl, p()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, []string{"create a.example.io", "create b.example.io"}, rec.take())

		// Without the label only the rule that selects every enrolled
		// workspace applies.
		cl, rec = newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady), boundBootstrap())
		_, err = newReconciler(cl, p()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, []string{"create b.example.io"}, rec.take())

		// A workspace that is not enrolled yet has no labels to select on.
		cl, rec = newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady))
		_, err = newReconciler(cl, p()).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, []string{"create bindings.core.platform-mesh.io"}, rec.take())
	})

	t.Run("a workspace without a type", func(t *testing.T) {
		t.Parallel()
		lc := logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady)
		lc.Annotations = nil
		cl, rec := newClient(t, lc, boundBootstrap())
		p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
		p.typesErr = errors.New("not asked")

		res, err := newReconciler(cl, p).Reconcile(t.Context(), request())
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{RequeueAfter: resync}, res)
		assert.Empty(t, rec.take(), "no path, so no rule selects it")
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")

		t.Run("reading the types", func(t *testing.T) {
			t.Parallel()
			p := newPlatform()
			p.typesErr = boom
			cl, _ := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady))
			_, err := newReconciler(cl, p).Reconcile(t.Context(), request())
			require.ErrorIs(t, err, boom)
		})

		t.Run("reading the rules", func(t *testing.T) {
			t.Parallel()
			p := newPlatform()
			p.rulesErr = boom
			cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady))
			_, err := newReconciler(cl, p).Reconcile(t.Context(), request())
			require.ErrorIs(t, err, boom)
			assert.Empty(t, rec.take())
		})

		t.Run("a sync that failed in part", func(t *testing.T) {
			t.Parallel()
			p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
			cl, rec := newClient(t, logicalCluster(kcpcorev1alpha1.LogicalClusterPhaseReady), boundBootstrap())
			rec.fail = func(op string, obj ctrlruntimeclient.Object) error {
				if op == "create" && obj.GetName() == exportA.Name {
					return boom
				}
				return nil
			}
			_, err := newReconciler(cl, p).Reconcile(t.Context(), request())
			require.ErrorIs(t, err, boom)
			require.ErrorContains(t, err, "creating APIBinding a.example.io: boom")
		})
	})
}

func TestNotBound(t *testing.T) {
	t.Parallel()

	bindings := []ManagedBinding{
		{Export: bootstrapRef, Required: true, Phase: phaseBound},
		{Export: exportA, Required: true, Phase: PhaseMissing, Message: "gone"},
		{Export: exportB, Phase: "Binding"},
	}
	assert.Equal(t, []string{"root:providers:a:a.example.io (Missing) gone"}, notBound(bindings, true))
	assert.Equal(t, []string{"root:providers:a:a.example.io (Missing) gone", "root:providers:b:b.example.io (Binding) "}, notBound(bindings, false))
	assert.Empty(t, notBound(nil, false))
}
