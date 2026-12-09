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

package policy_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/marketplace/pkg/policy"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

type tenants = providers

func tenantScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, pmmarketplacev1alpha1.AddToScheme(scheme), "adding the marketplace kinds to the scheme")
	require.NoError(t, kcpcorev1alpha1.AddToScheme(scheme), "adding the kcp core kinds to the scheme")
	return scheme
}

func TestReconcile(t *testing.T) {
	scheme := tenantScheme(t)
	org := &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "cluster",
			Annotations: map[string]string{"kcp.io/path": "root:orgs:acme"},
		},
	}
	engineering := &pmmarketplacev1alpha1.Policy{
		ObjectMeta: metav1.ObjectMeta{Name: "engineering"},
		Spec: pmmarketplacev1alpha1.PolicySpec{
			Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme:*"}},
			Rules: []pmmarketplacev1alpha1.Rule{{
				Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
				Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
			}},
		},
	}

	t.Run("PolicyInAnOrgWorkspace_WritesItsRBACIntoTheProviderWorkspace", func(t *testing.T) {
		org1 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err, "a run with one policy, its org workspace and one provider workspace")
		found := objectsIn(t, provider1)
		require.Len(t, found.ClusterRoles, 1, "provider1 must hold the ClusterRole for the bind on offer")
		named := map[string][]string{}
		for _, binding := range found.ClusterRoleBindings {
			for _, subject := range binding.Subjects {
				named[binding.Name] = append(named[binding.Name], subject.Name)
			}
		}
		expected := map[string][]string{"marketplace:org1:engineering:offer": {"system:cluster:org1"}}
		require.Equal(t, expected, named, "provider1 must hold one ClusterRoleBinding that names the org workspace")
	})

	t.Run("LogicalClusterWithoutPath_LeftOutAndNoError", func(t *testing.T) {
		org1 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(org.DeepCopy(), engineering.DeepCopy()).Build()
		team1 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}},
		).Build()
		workspaces := tenants{"org1": org1, "team1": team1}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(workspaces, workspaces, clients, clients.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err, "a run over a workspace whose LogicalCluster carries no path")
		found := objectsIn(t, provider1)
		named := map[string][]string{}
		for _, binding := range found.ClusterRoleBindings {
			for _, subject := range binding.Subjects {
				named[binding.Name] = append(named[binding.Name], subject.Name)
			}
		}
		expected := map[string][]string{"marketplace:org1:engineering:offer": {"system:cluster:org1"}}
		require.Equal(t, expected, named, "the workspace without a path must not be named")
	})

	for _, list := range []struct {
		name   string
		fails  func(ctrlruntimeclient.ObjectList) bool
		lister func(failing, healthy tenants) (policies, workspaces tenants)
	}{
		{
			name: "ListOfPoliciesFails_NothingIsWrittenOrDeleted",
			fails: func(list ctrlruntimeclient.ObjectList) bool {
				_, ok := list.(*pmmarketplacev1alpha1.PolicyList)
				return ok
			},
			lister: func(failing, healthy tenants) (tenants, tenants) { return failing, healthy },
		},
		{
			name: "ListOfLogicalClustersFails_NothingIsWrittenOrDeleted",
			fails: func(list ctrlruntimeclient.ObjectList) bool {
				_, ok := list.(*kcpcorev1alpha1.LogicalClusterList)
				return ok
			},
			lister: func(failing, healthy tenants) (tenants, tenants) { return healthy, failing },
		},
	} {
		t.Run(list.name, func(t *testing.T) {
			org1 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(org.DeepCopy(), engineering.DeepCopy()).Build()
			healthy := tenants{"org1": org1}
			provider1 := fake.NewClientBuilder().Build()
			clients := providers{"provider1": provider1}
			_, err := policy.NewReconciler(healthy, healthy, clients, clients.client).Reconcile(t.Context(), mcreconcile.Request{})
			require.NoError(t, err, "first run, while both lists work")
			before := objectsIn(t, provider1)
			unreachable := errors.New("the virtual workspace of the export cannot be reached")
			failing := tenants{"org1": fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
				List: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, objects ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
					if list.fails(objects) {
						return unreachable
					}
					return cl.List(ctx, objects, opts...)
				},
			}).Build()}
			policies, workspaces := list.lister(failing, healthy)
			reconciler := policy.NewReconciler(policies, workspaces, clients, clients.client)

			_, err = reconciler.Reconcile(t.Context(), mcreconcile.Request{})

			require.ErrorIs(t, err, unreachable, "the failed list must reach the caller, so the run is repeated")
			after := objectsIn(t, provider1)
			require.Equal(t, before, after, "provider1 must keep its objects when it is unknown what the policies ask for")
		})
	}

	t.Run("ProviderWorkspaceCannotBeReached_ErrorIsReturned", func(t *testing.T) {
		org1 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		clients := providers{}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorContains(t, err, "provider1", "what Apply could not write must reach the caller, so the run is repeated")
	})
}
