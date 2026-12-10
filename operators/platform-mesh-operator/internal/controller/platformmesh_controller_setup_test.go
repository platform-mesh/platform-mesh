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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	ctrlmanager "sigs.k8s.io/controller-runtime/pkg/manager"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
)

// recordingInformers is a fake cache that records the objects the controller asks informers for.
type recordingInformers struct {
	*informertest.FakeInformers
	mu    sync.Mutex
	kinds map[string]bool
}

func (c *recordingInformers) GetInformer(ctx context.Context, obj ctrlruntimeclient.Object, opts ...cache.InformerGetOption) (cache.Informer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	gvk, err := apiutil.GVKForObject(obj, c.Scheme)
	if err != nil {
		return nil, err
	}
	c.kinds[gvk.Kind] = true
	return c.FakeInformers.GetInformer(ctx, obj, opts...)
}

func (c *recordingInformers) watched(kind string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kinds[kind]
}

type informerCtrlManager struct {
	*fakeCtrlManager
	informers *recordingInformers
}

func (f *informerCtrlManager) GetCache() cache.Cache { return f.informers }

type informerManager struct {
	*fakeManager
	local     *informerCtrlManager
	runnables []mcmanager.Runnable
}

func (f *informerManager) GetLocalManager() ctrlmanager.Manager { return f.local }
func (f *informerManager) Add(r mcmanager.Runnable) error {
	f.runnables = append(f.runnables, r)
	return nil
}

func TestSetupWithManagerWatchesConfigMaps(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	base := newFakeManager(c, scheme)
	informers := &recordingInformers{FakeInformers: &informertest.FakeInformers{Scheme: scheme}, kinds: map[string]bool{}}
	mgr := &informerManager{fakeManager: base, local: &informerCtrlManager{fakeCtrlManager: base.fakeCtrlManager, informers: informers}}

	r := &PlatformMeshReconciler{client: c}
	require.NoError(t, r.SetupWithManager(mgr, &pmconfig.CommonServiceConfig{MaxConcurrentReconciles: 1}))
	require.Len(t, mgr.runnables, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = mgr.runnables[0].Start(ctx) }()
	require.Eventually(t, func() bool {
		return informers.watched("PlatformMesh") && informers.watched("ConfigMap")
	}, 5*time.Second, 50*time.Millisecond)
}
