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

package clustercache

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
)

type ClusterInfo struct {
	StoreID         string
	RESTMapper      meta.RESTMapper
	AccountName     string
	ParentClusterID string
}

type Provider interface {
	mcmanager.Runnable
	Get(clusterName multicluster.ClusterName) (ClusterInfo, bool)
	ClusterName(clusterPath string) (multicluster.ClusterName, bool)
}

var defaultBackoff = wait.Backoff{
	Duration: time.Second,
	Factor:   2.0,
	Jitter:   0.1,
	Steps:    9,
	Cap:      5 * time.Minute,
}

// ClusterGetter returns a cluster by name or kcp path.
type ClusterGetter interface {
	Get(ctx context.Context, clusterName multicluster.ClusterName) (cluster.Cluster, error)
}

type managerClusters struct{ mgr mcmanager.Manager }

func (m managerClusters) Get(ctx context.Context, clusterName multicluster.ClusterName) (cluster.Cluster, error) {
	return m.mgr.GetCluster(ctx, clusterName)
}

type resolver struct {
	cl     cluster.Cluster
	cancel context.CancelFunc
}

type clusterCache struct {
	cacheLock      sync.RWMutex
	cache          map[multicluster.ClusterName]ClusterInfo
	clustersByPath map[string]multicluster.ClusterName
	// mapperOwners records, per cluster, which resolve published the cached
	// RESTMapper. Only that resolve's APIBinding handler may reset it.
	mapperOwners map[multicluster.ClusterName]*mapperOwner

	resolversLock sync.Mutex
	resolvers     map[multicluster.ClusterName]*resolver

	// bindingWatches holds, per cluster, the APIBinding event handler that
	// resets the cached RESTMapper. A newer resolve replaces the older handler.
	bindingWatchesLock sync.Mutex
	bindingWatches     map[multicluster.ClusterName]*bindingWatch

	mgr     mcmanager.Manager
	backoff wait.Backoff
	// bindingSyncTimeout bounds the wait for the APIBinding handler to see the
	// current bindings before the RESTMapper is built.
	bindingSyncTimeout time.Duration
	// storeClusters serves Stores, which are exported by openfga.platform-mesh.io and not by the manager's export.
	storeClusters ClusterGetter
}

type Option func(*clusterCache)

func WithBackoff(b wait.Backoff) Option {
	return func(c *clusterCache) { c.backoff = b }
}

func WithBindingSyncTimeout(d time.Duration) Option {
	return func(c *clusterCache) { c.bindingSyncTimeout = d }
}

func WithStoreClusters(g ClusterGetter) Option {
	return func(c *clusterCache) { c.storeClusters = g }
}

func New(mgr mcmanager.Manager, opts ...Option) (*clusterCache, error) {
	c := &clusterCache{
		cache:          make(map[multicluster.ClusterName]ClusterInfo),
		clustersByPath: make(map[string]multicluster.ClusterName),
		mapperOwners:   make(map[multicluster.ClusterName]*mapperOwner),
		resolvers:      make(map[multicluster.ClusterName]*resolver),
		bindingWatches: make(map[multicluster.ClusterName]*bindingWatch),
		mgr:            mgr,
		backoff:        defaultBackoff,
		storeClusters:  managerClusters{mgr: mgr},

		bindingSyncTimeout: 30 * time.Second,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c, nil
}

func (c *clusterCache) Get(clusterName multicluster.ClusterName) (ClusterInfo, bool) {
	c.cacheLock.RLock()
	defer c.cacheLock.RUnlock()
	val, ok := c.cache[clusterName]
	return val, ok
}

func (c *clusterCache) ClusterName(clusterPath string) (multicluster.ClusterName, bool) {
	c.cacheLock.RLock()
	defer c.cacheLock.RUnlock()
	clusterName, ok := c.clustersByPath[clusterPath]
	return clusterName, ok
}

func (c *clusterCache) Engage(ctx context.Context, name multicluster.ClusterName, cl cluster.Cluster) error {
	klog.V(5).InfoS("Engaging cluster", "clusterName", name)

	c.resolversLock.Lock()
	defer c.resolversLock.Unlock()

	if old, ok := c.resolvers[name]; ok {
		if old.cl == cl {
			return nil
		}
		old.cancel()
		delete(c.resolvers, name)
	}

	resolveCtx, cancel := context.WithCancel(ctx)
	r := &resolver{cl: cl, cancel: cancel}
	c.resolvers[name] = r

	// Handle cluster discovery asynchronously in order to not block Engage() calls on
	// clusters with (hopefully just temporarily) missing permission claims.
	//
	// Always return nil: Clusters.Add removes the cluster if Engage errors, and
	// nothing re-drives it afterwards. Resolve in the background instead.
	go func() {
		c.resolve(resolveCtx, name, cl)

		c.resolversLock.Lock()
		defer c.resolversLock.Unlock()

		// cleanup if we're still active and have not been replaced by another Engage() call
		if c.resolvers[name] == r {
			delete(c.resolvers, name)
		}
	}()

	return nil
}

// resolve retries until it succeeds or ctx is cancelled. It loops by hand rather
// than via wait.ExponentialBackoffWithContext, which stops after Backoff.Steps;
// DelayFunc caps at Backoff.Cap and keeps returning it.
func (c *clusterCache) resolve(ctx context.Context, name multicluster.ClusterName, cl cluster.Cluster) {
	delay := c.backoff.DelayFunc()
	for {
		done, err := c.tryResolve(ctx, name, cl)
		if done {
			return
		}
		if err != nil {
			klog.V(5).ErrorS(err, "Failed to resolve cluster, will retry", "clusterName", name)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(delay()):
		}
	}
}

// tryResolve returns done=true when the cluster was cached or intentionally
// skipped, and (false, err) when it should be retried.
func (c *clusterCache) tryResolve(ctx context.Context, name multicluster.ClusterName, cl cluster.Cluster) (bool, error) {
	lc := unstructured.Unstructured{}
	lc.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "core.kcp.io",
		Version: "v1alpha1",
		Kind:    "LogicalCluster",
	})
	if err := cl.GetClient().Get(ctx, types.NamespacedName{Name: "cluster"}, &lc); err != nil {
		return false, err
	}

	annotationPath := lc.GetAnnotations()["kcp.io/path"]
	klog.V(5).InfoS("Retrieved logical cluster path", "clusterName", name, "path", annotationPath)

	const orgsPrefix = "root:orgs:"
	if !strings.HasPrefix(annotationPath, orgsPrefix) {
		klog.V(5).InfoS("Cluster path does not have orgs prefix, skipping", "clusterName", name, "path", annotationPath)
		return true, nil
	}

	orgName, _, _ := strings.Cut(annotationPath[len(orgsPrefix):], ":")
	accountName := logicalcluster.NewPath(annotationPath).Base()

	parentClusterID, found, err := unstructured.NestedString(lc.Object, "spec", "owner", "cluster")
	if err != nil {
		return false, err
	}
	if !found {
		return false, errors.New("owner.cluster not found in LogicalCluster spec")
	}

	store := unstructured.Unstructured{}
	store.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "openfga.platform-mesh.io",
		Version: "v1alpha1",
		Kind:    "Store",
	})
	orgsCluster, err := c.storeClusters.Get(ctx, "root:orgs")
	if err != nil {
		return false, err
	}
	if err := orgsCluster.GetClient().Get(ctx, types.NamespacedName{Name: orgName}, &store); err != nil {
		return false, err
	}

	storeID, found, err := unstructured.NestedString(store.Object, "status", "storeId")
	if err != nil {
		return false, err
	}
	if !found {
		return false, errors.New("storeId not found in Store status")
	}

	cfg := rest.CopyConfig(cl.GetConfig())

	parsed, err := url.Parse(cfg.Host)
	if err != nil {
		return false, err
	}

	path, err := url.JoinPath("clusters", name.String())
	if err != nil {
		return false, err
	}

	parsed.Path = path
	cfg.Host = parsed.String()

	httpClient, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return false, err
	}

	newRESTMapper := func() (meta.RESTMapper, error) {
		return apiutil.NewDynamicRESTMapper(cfg, httpClient)
	}

	// The dynamic RESTMapper only reloads a group it does not know yet. When a
	// bound schema changes, for example from namespaced to cluster-scoped, the
	// cached mapping stays stale. So reset the mapper when an APIBinding
	// changes. Set up that watch first and wait until it has seen the current
	// bindings, so the mapper built below is not older than the watch.
	owner := &mapperOwner{}
	watchErr := c.watchAPIBindings(ctx, name, cl, owner, newRESTMapper)

	restMapper, err := newRESTMapper()
	if err != nil {
		return false, err
	}

	c.cacheLock.Lock()
	select {
	case <-ctx.Done():
		// A later Engage replaced this resolve; its own resolve fills the cache.
		c.cacheLock.Unlock()
		return true, nil
	default:
	}
	c.mapperOwners[name] = owner
	c.cache[name] = ClusterInfo{
		StoreID:         storeID,
		RESTMapper:      restMapper,
		AccountName:     accountName,
		ParentClusterID: parentClusterID,
	}
	c.clustersByPath[annotationPath] = name
	c.cacheLock.Unlock()

	if watchErr != nil {
		// Keep serving the cluster with the new mapper, and resolve again: a
		// later try sets up the watch and builds a fresh mapper.
		return false, fmt.Errorf("failed to watch APIBindings, retrying: %w", watchErr)
	}

	klog.V(5).InfoS("Cached cluster info",
		"clusterName", name,
		"storeId", storeID,
		"accountName", accountName,
		"parentClusterID", parentClusterID)

	return true, nil
}

type bindingWatch struct {
	informer     cache.Informer
	registration toolscache.ResourceEventHandlerRegistration
	// stopCleanup disarms the cleanup that runs when the resolve context ends,
	// so a replaced watch is not kept until then.
	stopCleanup func() bool
}

func (w *bindingWatch) stop() {
	_ = w.informer.RemoveEventHandler(w.registration)
}

// watchAPIBindings resets the cached RESTMapper of the cluster whenever an
// APIBinding in it is deleted, or created or updated with changed bound
// resources. It returns when the handler has seen the current bindings. The
// handler is removed when ctx is done or when a later resolve of the same
// cluster registers its own handler. A resolve whose ctx is already done does
// not install its handler, so a replaced resolve cannot remove a newer one.
// mapperOwner identifies one resolve of a cluster.
type mapperOwner struct{ _ byte }

func (c *clusterCache) watchAPIBindings(ctx context.Context, name multicluster.ClusterName, cl cluster.Cluster, owner *mapperOwner, newRESTMapper func() (meta.RESTMapper, error)) error {
	inf, err := cl.GetCache().GetInformer(ctx, &kcpapisv1alpha1.APIBinding{}, cache.BlockUntilSynced(false))
	if err != nil {
		return err
	}

	reset := func() { c.resetRESTMapper(name, owner, newRESTMapper) }
	reg, err := inf.AddEventHandler(toolscache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(_ any, isInInitialList bool) {
			// The mapper is built after the initial list, so it already reflects these bindings.
			if !isInInitialList {
				reset()
			}
		},
		UpdateFunc: func(oldObj, newObj any) {
			oldBinding, okOld := oldObj.(*kcpapisv1alpha1.APIBinding)
			newBinding, okNew := newObj.(*kcpapisv1alpha1.APIBinding)
			if okOld && okNew && equality.Semantic.DeepEqual(oldBinding.Status.BoundResources, newBinding.Status.BoundResources) {
				return
			}
			reset()
		},
		DeleteFunc: func(_ any) { reset() },
	})
	if err != nil {
		return err
	}

	w := &bindingWatch{informer: inf, registration: reg}

	syncCtx, cancel := context.WithTimeout(ctx, c.bindingSyncTimeout)
	defer cancel()
	if !toolscache.WaitForCacheSync(syncCtx.Done(), reg.HasSynced) {
		w.stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("timed out waiting for the APIBinding handler to sync")
	}

	// Remove handlers outside bindingWatchesLock: removal takes informer locks,
	// and the lock is shared by all clusters.
	w.stopCleanup = context.AfterFunc(ctx, func() {
		c.bindingWatchesLock.Lock()
		if c.bindingWatches[name] == w {
			delete(c.bindingWatches, name)
		}
		c.bindingWatchesLock.Unlock()
		w.stop()
	})

	c.bindingWatchesLock.Lock()
	if err := ctx.Err(); err != nil {
		c.bindingWatchesLock.Unlock()
		w.stopCleanup()
		w.stop()
		return err
	}
	old := c.bindingWatches[name]
	c.bindingWatches[name] = w
	c.bindingWatchesLock.Unlock()
	if old != nil {
		old.stopCleanup()
		old.stop()
	}

	return nil
}

// resetRESTMapper replaces the cached RESTMapper of the cluster with a new,
// empty one. The new mapper runs discovery again on its next lookup. It does
// nothing when a later resolve has published the cached mapper: a callback of
// a removed handler can still be running.
func (c *clusterCache) resetRESTMapper(name multicluster.ClusterName, owner *mapperOwner, newRESTMapper func() (meta.RESTMapper, error)) {
	restMapper, err := newRESTMapper()
	if err != nil {
		klog.ErrorS(err, "Failed to reset RESTMapper", "clusterName", name)
		return
	}

	c.cacheLock.Lock()
	defer c.cacheLock.Unlock()
	info, ok := c.cache[name]
	if !ok || c.mapperOwners[name] != owner {
		return
	}
	info.RESTMapper = restMapper
	c.cache[name] = info
	klog.V(5).InfoS("Reset RESTMapper after APIBinding change", "clusterName", name)
}

func (c *clusterCache) Start(_ context.Context) error { // coverage-ignore
	return nil
}

var _ Provider = &clusterCache{}
