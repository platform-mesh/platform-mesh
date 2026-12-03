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

package clustercache_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/pm-openfga-authz-webhook/pkg/clustercache"
	"go.platform-mesh.io/pm-openfga-authz-webhook/pkg/handler/contextual"
	"go.platform-mesh.io/pm-openfga-authz-webhook/pkg/handler/mocks"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
)

// fakeCache serves one informer for every kind.
type fakeCache struct {
	cache.Cache
	informer cache.Informer
}

func (f *fakeCache) GetInformer(context.Context, ctrlruntimeclient.Object, ...cache.InformerGetOption) (cache.Informer, error) {
	return f.informer, nil
}

type fakeRegistration struct {
	toolscache.ResourceEventHandlerRegistration
	informer *fakeInformer
}

func (r *fakeRegistration) HasSynced() bool { return !r.informer.unsynced.Load() }

// fakeInformer records event handlers so a test can deliver APIBinding events.
// Its handlers report synced unless unsynced is set. The first failAdds
// AddEventHandler calls fail.
type fakeInformer struct {
	cache.Informer

	unsynced atomic.Bool
	failAdds atomic.Int32

	mu       sync.Mutex
	handlers map[*fakeRegistration]toolscache.ResourceEventHandler
}

func (f *fakeInformer) AddEventHandler(h toolscache.ResourceEventHandler) (toolscache.ResourceEventHandlerRegistration, error) {
	if f.failAdds.Add(-1) >= 0 {
		return nil, errors.New("injected AddEventHandler failure")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.handlers == nil {
		f.handlers = map[*fakeRegistration]toolscache.ResourceEventHandler{}
	}
	reg := &fakeRegistration{informer: f}
	f.handlers[reg] = h
	return reg, nil
}

func (f *fakeInformer) RemoveEventHandler(reg toolscache.ResourceEventHandlerRegistration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.handlers, reg.(*fakeRegistration))
	return nil
}

func (f *fakeInformer) each(fn func(toolscache.ResourceEventHandler)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.handlers {
		fn(h)
	}
}

func (f *fakeInformer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.handlers)
}

// discoveryServer serves kcp-style discovery for widgets.sample.example under
// /clusters/<name>. The scope of widgets can be switched at runtime, as it
// happens when an APIBinding moves to a schema with a different scope.
type discoveryServer struct {
	*httptest.Server
	namespaced atomic.Bool
}

func newDiscoveryServer(t *testing.T) *discoveryServer {
	t.Helper()
	d := &discoveryServer{}
	d.namespaced.Store(true)
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, path, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/clusters/"), "/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		var body any
		switch "/" + path {
		case "/api":
			body = &metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}}
		case "/api/v1":
			body = &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: "v1"}
		case "/apis":
			gv := metav1.GroupVersionForDiscovery{GroupVersion: "sample.example/v1", Version: "v1"}
			body = &metav1.APIGroupList{
				TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"},
				Groups:   []metav1.APIGroup{{Name: "sample.example", Versions: []metav1.GroupVersionForDiscovery{gv}, PreferredVersion: gv}},
			}
		case "/apis/sample.example/v1":
			body = &metav1.APIResourceList{
				TypeMeta:     metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"},
				GroupVersion: "sample.example/v1",
				APIResources: []metav1.APIResource{{
					Name:         "widgets",
					SingularName: "widget",
					Kind:         "Widget",
					Namespaced:   d.namespaced.Load(),
					Verbs:        metav1.Verbs{"get", "list", "watch", "create", "update", "patch", "delete"},
				}},
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(d.Close)
	return d
}

// engageResolved engages a cluster in cc that resolves at once against the
// discovery server, and returns the informer that receives its APIBinding events.
func engageResolved(ctx context.Context, t *testing.T, cc clustercache.Provider, name multicluster.ClusterName, host string) *fakeInformer {
	t.Helper()

	informer := &fakeInformer{}
	require.NoError(t, cc.Engage(ctx, name, resolvingCluster(t, name, host, informer, 1)))
	require.Eventually(t, func() bool {
		_, ok := cc.Get(name)
		return ok && informer.count() == 1
	}, 3*time.Second, time.Millisecond, "expected cluster %s to be cached and watched", name)
	return informer
}

// resolvingCluster returns a cluster whose LogicalCluster lookup succeeds
// lookups times, and whose APIBinding events go to informer.
func resolvingCluster(t *testing.T, name multicluster.ClusterName, host string, informer *fakeInformer, lookups int) *mocks.Cluster {
	t.Helper()

	cl := mocks.NewCluster(t)
	k8sClient := mocks.NewClient(t)
	cl.EXPECT().GetClient().Return(k8sClient)
	cl.EXPECT().GetConfig().Return(&rest.Config{Host: host})
	cl.EXPECT().GetCache().Return(&fakeCache{informer: informer})
	k8sClient.EXPECT().Get(mock.Anything, types.NamespacedName{Name: "cluster"}, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, _ ...ctrlruntimeclient.GetOption) error {
			lc := obj.(*unstructured.Unstructured)
			lc.SetAnnotations(map[string]string{"kcp.io/path": "root:orgs:myorg:" + string(name)})
			lc.Object["spec"] = map[string]any{"owner": map[string]any{"cluster": "parent-cluster-id"}}
			return nil
		}).Times(lookups)
	return cl
}

func newBindingCache(t *testing.T, opts ...clustercache.Option) clustercache.Provider {
	t.Helper()
	orgsCluster := mocks.NewCluster(t)
	orgsClient := mocks.NewClient(t)
	orgsCluster.EXPECT().GetClient().Return(orgsClient)
	orgsClient.EXPECT().Get(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
		RunAndReturn(func(_ context.Context, _ ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, _ ...ctrlruntimeclient.GetOption) error {
			obj.(*unstructured.Unstructured).Object = map[string]any{"status": map[string]any{"storeId": "store-id"}}
			return nil
		})
	cc, err := clustercache.New(mocks.NewManager(t), append([]clustercache.Option{
		clustercache.WithBackoff(fastBackoff),
		clustercache.WithStoreClusters(storeClusters{"root:orgs": orgsCluster}),
	}, opts...)...)
	require.NoError(t, err)
	return cc
}

func binding(cluster multicluster.ClusterName, schema string) *kcpapisv1alpha1.APIBinding {
	b := &kcpapisv1alpha1.APIBinding{ObjectMeta: metav1.ObjectMeta{
		Name:        "sample.example",
		Annotations: map[string]string{logicalcluster.AnnotationKey: string(cluster)},
	}}
	b.Status.BoundResources = []kcpapisv1alpha1.BoundAPIResource{{
		Group:    "sample.example",
		Resource: "widgets",
		Schema:   kcpapisv1alpha1.BoundAPIResourceSchema{Name: schema, UID: schema},
	}}
	return b
}

// parentOf returns the contextual parent tuple user of the widget object.
func parentOf(t *testing.T, cc clustercache.Provider, name multicluster.ClusterName, namespace string) string {
	t.Helper()
	info, ok := cc.Get(name)
	require.True(t, ok)
	in, err := contextual.BuildCheckInput(&authorizationv1.ResourceAttributes{
		Verb:      "get",
		Group:     "sample.example",
		Version:   "v1",
		Resource:  "widgets",
		Namespace: namespace,
		Name:      "sample-widget",
	}, "alice", string(name), info)
	require.NoError(t, err)
	for _, tuple := range in.ContextualTuples {
		if tuple.GetObject() == in.Object {
			return tuple.GetUser()
		}
	}
	t.Fatalf("no parent tuple for %s in %v", in.Object, in.ContextualTuples)
	return ""
}

const accountParent = "core_platform-mesh_io_account:parent-cluster-id/"

// TestClusterCache_APIBindingChangeRefreshesScope covers a bound resource that
// moves from a namespaced to a cluster-scoped schema while the webhook runs.
// The cached RESTMapper must not keep the namespace parent.
func TestClusterCache_APIBindingChangeRefreshesScope(t *testing.T) {
	disco := newDiscoveryServer(t)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const ws = multicluster.ClusterName("ws")
	informer := engageResolved(ctx, t, cc, ws, disco.URL)

	assert.Equal(t, "core_namespace:ws/sample-space", parentOf(t, cc, ws, "sample-space"))

	disco.namespaced.Store(false)
	old, updated := binding(ws, "v1.widgets.sample.example"), binding(ws, "v2.widgets.sample.example")
	informer.each(func(h toolscache.ResourceEventHandler) { h.OnUpdate(old, updated) })

	assert.Equal(t, accountParent+"ws", parentOf(t, cc, ws, ""),
		"after the APIBinding moved to a cluster-scoped schema, the widget must have the account as parent")
}

// TestClusterCache_APIBindingEventsKeepUnrelatedMappers verifies that events
// that do not change bound resources keep the mapper, and that an event in one
// workspace does not reset the mapper of another workspace.
func TestClusterCache_APIBindingEventsKeepUnrelatedMappers(t *testing.T) {
	disco := newDiscoveryServer(t)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const wsA, wsB = multicluster.ClusterName("ws-a"), multicluster.ClusterName("ws-b")
	informerA := engageResolved(ctx, t, cc, wsA, disco.URL)
	_ = engageResolved(ctx, t, cc, wsB, disco.URL)

	assert.Equal(t, "core_namespace:ws-a/sample-space", parentOf(t, cc, wsA, "sample-space"))
	assert.Equal(t, "core_namespace:ws-b/sample-space", parentOf(t, cc, wsB, "sample-space"))
	infoA, _ := cc.Get(wsA)
	infoB, _ := cc.Get(wsB)

	// Initial list and status-only updates do not reset the mapper.
	same := binding(wsA, "v1.widgets.sample.example")
	conditionOnly := same.DeepCopy()
	conditionOnly.Generation = 2
	informerA.each(func(h toolscache.ResourceEventHandler) {
		h.OnAdd(same, true)
		h.OnUpdate(same, conditionOnly)
	})
	got, _ := cc.Get(wsA)
	assert.Same(t, infoA.RESTMapper, got.RESTMapper, "unchanged bound resources must keep the mapper")

	// A schema change in ws-a resets only ws-a.
	disco.namespaced.Store(false)
	informerA.each(func(h toolscache.ResourceEventHandler) {
		h.OnUpdate(same, binding(wsA, "v2.widgets.sample.example"))
	})
	got, _ = cc.Get(wsB)
	assert.Same(t, infoB.RESTMapper, got.RESTMapper, "an event in ws-a must not reset ws-b")
	assert.Equal(t, accountParent+"ws-a", parentOf(t, cc, wsA, ""))
	assert.Equal(t, "core_namespace:ws-b/sample-space", parentOf(t, cc, wsB, "sample-space"))

	// Deleting a binding resets the mapper.
	beforeDelete, _ := cc.Get(wsA)
	informerA.each(func(h toolscache.ResourceEventHandler) { h.OnDelete(same) })
	got, _ = cc.Get(wsA)
	assert.NotSame(t, beforeDelete.RESTMapper, got.RESTMapper, "a deleted binding must reset the mapper")
}

// TestClusterCache_APIBindingWatchStopsWithContext verifies the event handler
// is removed when the cluster context ends.
func TestClusterCache_APIBindingWatchStopsWithContext(t *testing.T) {
	disco := newDiscoveryServer(t)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())

	informer := engageResolved(ctx, t, cc, "ws", disco.URL)
	cancel()
	assert.Eventually(t, func() bool { return informer.count() == 0 }, time.Second, time.Millisecond)
}

// TestClusterCache_MapperIsBuiltAfterTheInitialBindings covers a schema
// change that the informer delivers only with its first list. The cluster is
// cached only after the handler has seen that list, so its mapper is current.
func TestClusterCache_MapperIsBuiltAfterTheInitialBindings(t *testing.T) {
	disco := newDiscoveryServer(t)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const ws = multicluster.ClusterName("ws")
	informer := &fakeInformer{}
	informer.unsynced.Store(true)
	require.NoError(t, cc.Engage(ctx, ws, resolvingCluster(t, ws, disco.URL, informer, 1)))

	require.Eventually(t, func() bool { return informer.count() == 1 }, 3*time.Second, time.Millisecond)
	_, cached := cc.Get(ws)
	assert.False(t, cached, "the cluster must not be cached before the APIBinding handler has synced")

	// The first list carries the binding that is now cluster-scoped.
	disco.namespaced.Store(false)
	informer.each(func(h toolscache.ResourceEventHandler) { h.OnAdd(binding(ws, "v2.widgets.sample.example"), true) })
	informer.unsynced.Store(false)

	require.Eventually(t, func() bool { _, ok := cc.Get(ws); return ok }, 3*time.Second, time.Millisecond)
	assert.Equal(t, accountParent+"ws", parentOf(t, cc, ws, ""))
}

// TestClusterCache_APIBindingWatchIsRetried covers a failed handler
// registration. The cluster is served at once and the watch is set up on a
// later try.
func TestClusterCache_APIBindingWatchIsRetried(t *testing.T) {
	disco := newDiscoveryServer(t)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const ws = multicluster.ClusterName("ws")
	informer := &fakeInformer{}
	informer.failAdds.Store(1)
	require.NoError(t, cc.Engage(ctx, ws, resolvingCluster(t, ws, disco.URL, informer, 2)))

	require.Eventually(t, func() bool {
		_, ok := cc.Get(ws)
		return ok && informer.count() == 1
	}, 3*time.Second, time.Millisecond, "the watch must be set up on a retry")
	assert.Equal(t, "core_namespace:ws/sample-space", parentOf(t, cc, ws, "sample-space"))

	disco.namespaced.Store(false)
	informer.each(func(h toolscache.ResourceEventHandler) {
		h.OnUpdate(binding(ws, "v1.widgets.sample.example"), binding(ws, "v2.widgets.sample.example"))
	})
	assert.Equal(t, accountParent+"ws", parentOf(t, cc, ws, ""))
}

// TestClusterCache_ReplacedResolveKeepsTheNewerWatch covers two Engage calls
// for one workspace whose resolves finish in reverse order. The older resolve
// must not replace the newer handler or mapper.
func TestClusterCache_ReplacedResolveKeepsTheNewerWatch(t *testing.T) {
	oldDisco, newDisco := newDiscoveryServer(t), newDiscoveryServer(t)
	newDisco.namespaced.Store(false)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const ws = multicluster.ClusterName("ws")
	oldInformer := &fakeInformer{}
	oldInformer.unsynced.Store(true)
	require.NoError(t, cc.Engage(ctx, ws, resolvingCluster(t, ws, oldDisco.URL, oldInformer, 1)))
	require.Eventually(t, func() bool { return oldInformer.count() == 1 }, 3*time.Second, time.Millisecond)

	newInformer := engageResolved(ctx, t, cc, ws, newDisco.URL)
	oldInformer.unsynced.Store(false) // the older resolve may now continue

	assert.Eventually(t, func() bool { return oldInformer.count() == 0 }, 3*time.Second, time.Millisecond,
		"the replaced resolve must remove its own handler")
	assert.Never(t, func() bool { return newInformer.count() != 1 }, 300*time.Millisecond, 10*time.Millisecond,
		"the newer handler must stay")
	assert.Equal(t, accountParent+"ws", parentOf(t, cc, ws, ""), "the newer mapper must stay")
}

// TestClusterCache_RemovedHandlerCannotResetTheNewerMapper covers a callback of
// a replaced resolve that is still running after its handler was removed. It
// must not replace the mapper that the newer resolve published.
func TestClusterCache_RemovedHandlerCannotResetTheNewerMapper(t *testing.T) {
	oldDisco, newDisco := newDiscoveryServer(t), newDiscoveryServer(t)
	newDisco.namespaced.Store(false)
	cc := newBindingCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	const ws = multicluster.ClusterName("ws")
	oldInformer := engageResolved(ctx, t, cc, ws, oldDisco.URL)
	var oldHandlers []toolscache.ResourceEventHandler
	oldInformer.each(func(h toolscache.ResourceEventHandler) { oldHandlers = append(oldHandlers, h) })
	require.Len(t, oldHandlers, 1)

	before, _ := cc.Get(ws)
	_ = engageResolved(ctx, t, cc, ws, newDisco.URL)
	require.Eventually(t, func() bool { return oldInformer.count() == 0 }, 3*time.Second, time.Millisecond)
	// The old handler is removed before the newer mapper is published.
	require.Eventually(t, func() bool {
		info, _ := cc.Get(ws)
		return info.RESTMapper != before.RESTMapper
	}, 3*time.Second, time.Millisecond)
	assert.Equal(t, accountParent+"ws", parentOf(t, cc, ws, ""))
	published, _ := cc.Get(ws)

	// The removed handler delivers one more event.
	oldHandlers[0].OnUpdate(binding(ws, "v1.widgets.sample.example"), binding(ws, "v2.widgets.sample.example"))

	got, _ := cc.Get(ws)
	assert.Same(t, published.RESTMapper, got.RESTMapper, "a removed handler must not reset the newer mapper")
	assert.Equal(t, accountParent+"ws", parentOf(t, cc, ws, ""))
}
