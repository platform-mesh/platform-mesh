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

package authz

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/workqueue"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

// aggregate lists across workspaces, as an export's aggregate cache does.
// Appending a workspace models the cache learning about it.
type aggregate struct{ workspaces []ctrlruntimeclient.Client }

func (a *aggregate) List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
	var all []runtime.Object
	for _, c := range a.workspaces {
		l, ok := list.DeepCopyObject().(ctrlruntimeclient.ObjectList)
		if !ok {
			return fmt.Errorf("unexpected list %T", list)
		}
		if err := c.List(ctx, l, opts...); err != nil {
			return err
		}
		items, err := meta.ExtractList(l)
		if err != nil {
			return err
		}
		all = append(all, items...)
	}
	return meta.SetList(list, all)
}

// accountWorkspace returns a workspace holding the AccountInfo of the account
// in cluster, a child of parent unless parent is empty.
func accountWorkspace(s *runtime.Scheme, cluster, parent string, objects ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	info := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
	info.Spec.Account = pmcorev1alpha1.AccountLocation{Name: cluster, GeneratedClusterId: cluster, OriginClusterId: parent}
	if parent != "" {
		info.Spec.ParentAccount = &pmcorev1alpha1.AccountLocation{GeneratedClusterId: parent}
	}
	objects = append(objects, info)
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objects...).Build()
}

func TestDescendantInheritanceAndBindingEvents(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	alice := pmauthorization.NewBinding("alice", owner, "alice")
	alice.Subjects = append(alice.Subjects, rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: "team"})
	inherited := pmauthorization.NewBinding(inheritedOwnersBinding, owner, "unrelated")
	inherited.Labels[pmauthorization.InheritedLabel] = "true"
	bob := pmauthorization.NewBinding("bob", member, "bob")
	childAccount := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "child", UID: "child-id"}}
	grandchildAccount := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "grandchild", UID: "grandchild-id"}}
	org := accountWorkspace(s, "org", "", alice, bob, inherited, childAccount)
	child := accountWorkspace(s, "child", "org", grandchildAccount)
	grandchild := accountWorkspace(s, "grandchild", "child")
	other := accountWorkspace(s, "other", "")
	r := &AccountReconciler{Backend: pmauthorization.BackendKube, Workspaces: allFrom(reach(map[string]ctrlruntimeclient.Client{"org": org, "child": child, "grandchild": grandchild, "other": other}))}
	r.Accounts = &aggregate{[]ctrlruntimeclient.Client{org, child, grandchild, other}}
	handler := r.bindingEvent("assignments/org", nil)
	for _, step := range []struct {
		name    string
		binding *rbacv1.ClusterRoleBinding
		revoke  bool
		want    []mcreconcile.Request
	}{
		{name: "member only enqueues its workspace", binding: bob, want: []mcreconcile.Request{workspaceRequest("org")}},
		{name: "inherited binding is never inherited again", binding: inherited, want: []mcreconcile.Request{workspaceRequest("org")}},
		{name: "owner enqueues descendants", binding: alice, want: []mcreconcile.Request{workspaceRequest("org"), workspaceRequest(descendantsRequestPrefix + "org")}},
		{name: "deleting an owner enqueues descendants", binding: alice, revoke: true, want: []mcreconcile.Request{workspaceRequest("org"), workspaceRequest(descendantsRequestPrefix + "org")}},
	} {
		t.Run(step.name, func(t *testing.T) {
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[mcreconcile.Request]())
			defer q.ShutDown()
			if step.revoke {
				require.NoError(t, org.Delete(ctx, step.binding))
				handler.Delete(ctx, event.TypedDeleteEvent[ctrlruntimeclient.Object]{Object: step.binding}, q)
			} else {
				handler.Create(ctx, event.TypedCreateEvent[ctrlruntimeclient.Object]{Object: step.binding}, q)
			}
			var requests []mcreconcile.Request
			for q.Len() > 0 {
				request, _ := q.Get()
				requests = append(requests, request)
				q.Done(request)
			}
			require.ElementsMatch(t, step.want, requests)
			if step.binding != alice {
				return
			}
			var enqueued []mcreconcile.Request
			r.enqueue = func(request mcreconcile.Request) { enqueued = append(enqueued, request) }
			original := r.Accounts
			r.Accounts = failingAccountLister{}
			_, err := r.Reconcile(ctx, workspaceRequest(descendantsRequestPrefix+"org"))
			require.ErrorContains(t, err, "listing AccountInfos")
			require.Empty(t, enqueued)
			r.Accounts = original
			_, err = r.Reconcile(ctx, workspaceRequest(descendantsRequestPrefix+"org"))
			require.NoError(t, err)
			require.ElementsMatch(t, []mcreconcile.Request{workspaceRequest("child"), workspaceRequest("grandchild")}, enqueued)
			for _, name := range []string{"child", "grandchild"} {
				ws, err := r.Workspaces.Authorization(name)
				require.NoError(t, err)
				require.NoError(t, r.reconcileWorkspace(ctx, name))
				var got rbacv1.ClusterRoleBinding
				err = ws.Get(ctx, ctrlruntimeclient.ObjectKey{Name: inheritedOwnersBinding}, &got)
				if step.revoke {
					require.True(t, apierrors.IsNotFound(err))
				} else {
					require.NoError(t, err)
					require.ElementsMatch(t, alice.Subjects, got.Subjects)
					_, ok := pmauthorization.RoleOf(&got)
					require.False(t, ok)
				}
			}
		})
	}
}

type failingAccountLister struct{}

func (failingAccountLister) List(context.Context, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
	return fmt.Errorf("listing AccountInfos")
}

func TestRevocationDoesNotDependOnProviderCatalog(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "child", UID: "child-id"}}
	parent := accountWorkspace(s, "org", "", account)
	provider := accountWorkspace(s, "provider", "")
	child := accountWorkspace(s, "child", "org", binding("provider-binding", "example.io", "provider", bound("example.io", "widgets")))
	inherited := pmauthorization.NewBinding(inheritedOwnersBinding, owner, "former-owner")
	inherited.Labels[pmauthorization.InheritedLabel] = "true"
	require.NoError(t, child.Create(ctx, inherited))
	parentBinding := pmauthorization.NewBinding("platform-mesh:account:child:owner", owner, "former-owner")
	parentBinding.RoleRef.Name = parentBinding.Name
	require.NoError(t, parent.Create(ctx, parentBinding))
	r := AccountReconciler{
		Backend:    pmauthorization.BackendKube,
		Workspaces: allFrom(reach(map[string]ctrlruntimeclient.Client{"org": parent, "child": child, "provider": provider})),
	}
	r.Workspaces.Providers = func(string) (ctrlruntimeclient.Client, error) { return nil, fmt.Errorf("provider unavailable") }
	require.ErrorContains(t, r.reconcileWorkspace(ctx, "child"), "provider unavailable")
	for _, item := range []struct {
		client ctrlruntimeclient.Client
		object *rbacv1.ClusterRoleBinding
	}{{child, inherited}, {parent, parentBinding}} {
		require.True(t, apierrors.IsNotFound(item.client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(item.object), item.object)), item.object.Name)
	}
}

func TestConsumerRequests(t *testing.T) {
	s := testScheme(t)
	makeBinding := func(name, consumer, provider string) *kcpapisv1alpha2.APIBinding {
		b := binding(name, name, provider)
		b.Annotations = map[string]string{"kcp.io/cluster": consumer}
		return b
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		makeBinding("one", "a", "provider"),
		makeBinding("two", "a", "provider"),
		makeBinding("three", "b", "provider"),
		makeBinding("four", "c", "other"),
	).Build()
	requests, err := consumerRequests(t.Context(), c, "provider")
	require.NoError(t, err)
	require.ElementsMatch(t, []mcreconcile.Request{workspaceRequest("a"), workspaceRequest("b")}, requests)
}
