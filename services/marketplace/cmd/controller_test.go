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

package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

func TestSameRequest(t *testing.T) {
	t.Run("events of several kinds from several workspaces", func(t *testing.T) {
		queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[mcreconcile.Request]())
		t.Cleanup(queue.ShutDown)
		policy := &pmmarketplacev1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: "engineering"}}
		logicalCluster := &kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}}
		binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "marketplace:org1:engineering:offer"}}

		sameRequest("policies#org1", nil).Create(t.Context(), event.TypedCreateEvent[ctrlruntimeclient.Object]{Object: policy}, queue)
		sameRequest("tenants#team1", nil).Update(t.Context(), event.TypedUpdateEvent[ctrlruntimeclient.Object]{ObjectOld: logicalCluster, ObjectNew: logicalCluster}, queue)
		sameRequest("providers#provider1", nil).Delete(t.Context(), event.TypedDeleteEvent[ctrlruntimeclient.Object]{Object: binding}, queue)

		require.Equal(t, 1, queue.Len(),
			"three events must leave one request in the queue: one run, not one run each")
		request, _ := queue.Get()
		require.Equal(t, mcreconcile.Request{}, request,
			"the request must not carry the workspace or the object of an event")
	})
}

func TestFromProvider(t *testing.T) {
	cases := []struct {
		name    string
		cluster multicluster.ClusterName
		engaged bool
	}{
		{name: "workspace of that provider", cluster: "policies#org1", engaged: true},
		{name: "workspace of another provider", cluster: "tenants#org1"},
		{name: "provider name is only a prefix of the other", cluster: "policies-old#org1"},
		{name: "workspace without a provider name", cluster: "org1"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			engaged := fromProvider("policies")(c.cluster, nil)

			require.Equal(t, c.engaged, engaged,
				"whether the provider policies watches workspace %s, expected %t", c.cluster, c.engaged)
		})
	}
}
