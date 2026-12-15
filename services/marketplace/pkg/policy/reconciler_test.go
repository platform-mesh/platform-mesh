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

	rbacv1 "k8s.io/api/rbac/v1"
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

func orgWorkspace(scheme *runtime.Scheme, objects ...ctrlruntimeclient.Object) *fake.ClientBuilder {
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&pmmarketplacev1alpha1.Policy{}).WithObjects(objects...)
}

func conditionsOf(t *testing.T, cl ctrlruntimeclient.Client, name string) []metav1.Condition {
	t.Helper()
	var found pmmarketplacev1alpha1.Policy
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, &found), "reading Policy %s", name)
	for i := range found.Status.Conditions {
		found.Status.Conditions[i].LastTransitionTime = metav1.Time{}
	}
	return found.Status.Conditions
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

	t.Run("policy in an org workspace", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err,
			"a run with one policy, its org workspace and one provider workspace must succeed")
		found := objectsIn(t, provider1)
		require.Len(t, found.ClusterRoles, 1,
			"the RBAC of the policy must be written into the provider workspace: provider1 must hold the ClusterRole for the bind on offer")
		named := subjectNames(found.ClusterRoleBindings)
		expected := map[string][]string{
			"marketplace:org1:engineering:offer": {"system:cluster:org1", "system:kcp:apibinding:cluster:org1"},
		}
		require.Equal(t, expected, named,
			"provider1 must hold one ClusterRoleBinding, and it must name the org workspace")
	})

	t.Run("workspace without a path", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		team1 := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			&kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster"}},
		).Build()
		workspaces := tenants{"org1": org1, "team1": team1}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(workspaces, workspaces, clients, clients.client, workspaces.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err,
			"a workspace whose LogicalCluster carries no path is not an error, the run must succeed")
		found := objectsIn(t, provider1)
		named := subjectNames(found.ClusterRoleBindings)
		expected := map[string][]string{
			"marketplace:org1:engineering:offer": {"system:cluster:org1", "system:kcp:apibinding:cluster:org1"},
		}
		require.Equal(t, expected, named,
			"the workspace without a path must be left out: the ClusterRoleBinding names the org workspace only")
	})

	for _, list := range []struct {
		name   string
		fails  func(ctrlruntimeclient.ObjectList) bool
		lister func(failing, healthy tenants) (policies, workspaces tenants)
	}{
		{
			name: "list of Policies fails",
			fails: func(list ctrlruntimeclient.ObjectList) bool {
				_, ok := list.(*pmmarketplacev1alpha1.PolicyList)
				return ok
			},
			lister: func(failing, healthy tenants) (tenants, tenants) { return failing, healthy },
		},
		{
			name: "list of LogicalClusters fails",
			fails: func(list ctrlruntimeclient.ObjectList) bool {
				_, ok := list.(*kcpcorev1alpha1.LogicalClusterList)
				return ok
			},
			lister: func(failing, healthy tenants) (tenants, tenants) { return healthy, failing },
		},
	} {
		t.Run(list.name, func(t *testing.T) {
			org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
			healthy := tenants{"org1": org1}
			provider1 := fake.NewClientBuilder().Build()
			clients := providers{"provider1": provider1}
			_, err := policy.NewReconciler(healthy, healthy, clients, clients.client, healthy.client).Reconcile(t.Context(), mcreconcile.Request{})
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
			reconciler := policy.NewReconciler(policies, workspaces, clients, clients.client, healthy.client)

			_, err = reconciler.Reconcile(t.Context(), mcreconcile.Request{})

			require.ErrorIs(t, err, unreachable,
				"the failed list must reach the caller, so the run is repeated")
			after := objectsIn(t, provider1)
			require.Equal(t, before, after,
				"nothing may be written or deleted in provider1 while it is unknown what the policies ask for")
		})
	}

	t.Run("provider workspace does not take part", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		clients := providers{}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorContains(t, err, "provider1",
			"what Apply could not write must reach the caller as an error that names the provider workspace, so the run is repeated")
	})

	applied := metav1.Condition{
		Type:    "Ready",
		Status:  metav1.ConditionTrue,
		Reason:  "Applied",
		Message: "The ClusterRoles and ClusterRoleBindings for the exports are in the provider workspaces.",
	}
	sales := engineering.DeepCopy()
	sales.Name = "sales"
	sales.Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "catalog"}}

	t.Run("policy at generation 3", func(t *testing.T) {
		edited := engineering.DeepCopy()
		edited.Generation = 3
		org1 := orgWorkspace(scheme, org.DeepCopy(), edited).Build()
		orgs := tenants{"org1": org1}
		clients := providers{"provider1": fake.NewClientBuilder().Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err,
			"a run that writes the RBAC of one policy must succeed")
		expected := applied
		expected.ObservedGeneration = 3
		found := conditionsOf(t, org1, "engineering")
		require.Equal(t, []metav1.Condition{expected}, found,
			"once its RBAC is written the Policy must carry one condition: Ready, reason Applied, for the generation that was read")
	})

	t.Run("subject matches no workspace", func(t *testing.T) {
		unmatched := engineering.DeepCopy()
		unmatched.Spec.Subjects = []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme:team-x"}}
		org1 := orgWorkspace(scheme, org.DeepCopy(), unmatched).Build()
		orgs := tenants{"org1": org1}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err,
			"a policy whose only subject is a workspace that does not exist is not an error, the run must succeed")
		expected := []metav1.Condition{{
			Type:    "Ready",
			Status:  metav1.ConditionFalse,
			Reason:  "NoWorkspaces",
			Message: "No subject names a workspace that the marketplace knows inside the workspace of the Policy.",
		}}
		found := conditionsOf(t, org1, "engineering")
		require.Equal(t, expected, found,
			"the Policy must say that it has no effect: not Ready, reason NoWorkspaces")
		written := objectsIn(t, provider1)
		require.Empty(t, written.ClusterRoles,
			"no ClusterRole may be written for a policy whose subjects match no workspace")
		require.Empty(t, written.ClusterRoleBindings,
			"no ClusterRoleBinding may be written for a policy whose subjects match no workspace")
	})

	t.Run("one of two policies blocked by a foreign ClusterRole", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy(), sales.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		provider1 := fake.NewClientBuilder().WithObjects(
			&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "marketplace:org1:sales:catalog"}},
		).Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorContains(t, err, "marketplace:org1:sales:catalog",
			"the ClusterRole that exists without the marketplace's label must reach the caller, so the run is repeated")
		require.Equal(t, []metav1.Condition{applied}, conditionsOf(t, org1, "engineering"),
			"the policy whose RBAC is written must be Ready, whatever happened to the other policy")
		found := conditionsOf(t, org1, "sales")
		expected := []metav1.Condition{{
			Type:    "Ready",
			Status:  metav1.ConditionFalse,
			Reason:  "ApplyFailed",
			Message: `creating ClusterRole marketplace:org1:sales:catalog in provider workspace provider1: clusterroles.rbac.authorization.k8s.io "marketplace:org1:sales:catalog" already exists`,
		}}
		require.Equal(t, expected, found,
			"only the policy whose ClusterRole could not be written must be not Ready, and its condition must say why")
	})

	t.Run("same policy name in two orgs, one blocked", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		globex := org.DeepCopy()
		globex.Annotations["kcp.io/path"] = "root:orgs:globex"
		other := engineering.DeepCopy()
		other.Spec.Subjects = []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:globex"}}
		other.Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "catalog"}}
		org2 := orgWorkspace(scheme, globex, other).Build()
		orgs := tenants{"org1": org1, "org2": org2}
		provider1 := fake.NewClientBuilder().WithObjects(
			&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "marketplace:org2:engineering:catalog"}},
		).Build()
		clients := providers{"provider1": provider1}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.Error(t, err,
			"the ClusterRole of the policy in org2 exists without the marketplace's label, so the run must return an error")
		require.Equal(t, []metav1.Condition{applied}, conditionsOf(t, org1, "engineering"),
			"the policy in org1 must be Ready: its RBAC is written, and the failure belongs to the policy of the same name in org2")
		found := conditionsOf(t, org2, "engineering")
		require.Len(t, found, 1,
			"the policy in org2 must carry one condition")
		require.Equal(t, "ApplyFailed", found[0].Reason,
			"only the policy in org2 must say that its RBAC could not be written")
	})

	t.Run("ClusterRoleBinding refused on create", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		clients := providers{"provider1": fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, object ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
				if _, ok := object.(*rbacv1.ClusterRoleBinding); ok {
					return errors.New("the API server refused the create")
				}
				return cl.Create(ctx, object, opts...)
			},
		}).Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.Error(t, err,
			"the refused ClusterRoleBinding must reach the caller, so the run is repeated")
		expected := []metav1.Condition{{
			Type:    "Ready",
			Status:  metav1.ConditionFalse,
			Reason:  "ApplyFailed",
			Message: "creating ClusterRoleBinding marketplace:org1:engineering:offer in provider workspace provider1: the API server refused the create",
		}}
		found := conditionsOf(t, org1, "engineering")
		require.Equal(t, expected, found,
			"the policy whose ClusterRoleBinding could not be created must be not Ready, and its condition must say why")
	})

	for _, object := range []struct {
		name    string
		change  func(*testing.T, ctrlruntimeclient.Client)
		message string
	}{
		{
			name: "ClusterRole edited to name another policy, repair refused",
			change: func(t *testing.T, provider1 ctrlruntimeclient.Client) {
				t.Helper()
				var role rbacv1.ClusterRole
				require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &role),
					"reading the ClusterRole in provider1")
				role.Annotations["marketplace.platform-mesh.io/policy-cluster"] = "org2"
				role.Annotations["marketplace.platform-mesh.io/policy"] = "sales"
				role.Rules[0].ResourceNames = nil
				require.NoError(t, provider1.Update(t.Context(), &role),
					"changing the annotations and the rules of the ClusterRole in provider1")
			},
			message: "updating ClusterRole marketplace:org1:engineering:offer in provider workspace provider1: the API server refused the update",
		},
		{
			name: "ClusterRoleBinding edited to name another policy, repair refused",
			change: func(t *testing.T, provider1 ctrlruntimeclient.Client) {
				t.Helper()
				var binding rbacv1.ClusterRoleBinding
				require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &binding),
					"reading the ClusterRoleBinding in provider1")
				binding.Annotations["marketplace.platform-mesh.io/policy-cluster"] = "org2"
				binding.Annotations["marketplace.platform-mesh.io/policy"] = "sales"
				binding.Subjects = nil
				require.NoError(t, provider1.Update(t.Context(), &binding),
					"changing the annotations and the subjects of the ClusterRoleBinding in provider1")
			},
			message: "updating ClusterRoleBinding marketplace:org1:engineering:offer in provider workspace provider1: the API server refused the update",
		},
	} {
		t.Run(object.name, func(t *testing.T) {
			org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
			globex := org.DeepCopy()
			globex.Annotations["kcp.io/path"] = "root:orgs:globex"
			other := sales.DeepCopy()
			other.Spec.Subjects = []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:globex"}}
			org2 := orgWorkspace(scheme, globex, other).Build()
			orgs := tenants{"org1": org1, "org2": org2}
			refusing := false
			provider1 := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, changed ctrlruntimeclient.Object, opts ...ctrlruntimeclient.UpdateOption) error {
					if refusing {
						return errors.New("the API server refused the update")
					}
					return cl.Update(ctx, changed, opts...)
				},
			}).Build()
			clients := providers{"provider1": provider1}
			reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)
			_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})
			require.NoError(t, err, "first run, which writes the RBAC of both policies")
			object.change(t, provider1)
			refusing = true

			_, err = reconciler.Reconcile(t.Context(), mcreconcile.Request{})

			require.Error(t, err,
				"the refused repair must reach the caller, so the run is repeated")
			expected := []metav1.Condition{{
				Type:    "Ready",
				Status:  metav1.ConditionFalse,
				Reason:  "ApplyFailed",
				Message: object.message,
			}}
			require.Equal(t, expected, conditionsOf(t, org1, "engineering"),
				"the policy that asks for the object must be not Ready and say that the update was refused")
			require.Equal(t, []metav1.Condition{applied}, conditionsOf(t, org2, "sales"),
				"the policy that somebody wrote into the annotations in provider1 must stay Ready: a failure follows what the policies ask for, not what an object in a provider workspace says")
		})
	}

	t.Run("two exports in a provider that does not take part", func(t *testing.T) {
		both := engineering.DeepCopy()
		both.Spec.Rules[0].Exports = append(both.Spec.Rules[0].Exports, pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "catalog"})
		org1 := orgWorkspace(scheme, org.DeepCopy(), both).Build()
		orgs := tenants{"org1": org1}
		clients := providers{}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.Error(t, err,
			"a provider workspace that does not take part must reach the caller, so the run is repeated")
		found := conditionsOf(t, org1, "engineering")
		require.Len(t, found, 1,
			"the Policy must carry one condition")
		require.Equal(t, "ApplyFailed", found[0].Reason,
			"the Policy must be not Ready and say that its RBAC could not be written")
		require.Contains(t, found[0].Message, "marketplace:org1:engineering:offer",
			"the condition must name every object that could not be written: the ClusterRole for offer is missing")
		require.Contains(t, found[0].Message, "marketplace:org1:engineering:catalog",
			"the condition must name every object that could not be written: the ClusterRole for catalog is missing")
	})

	t.Run("provider joins after a failed run", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		clients := providers{}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)
		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})
		require.Error(t, err, "first run, while provider1 does not take part")
		clients["provider1"] = fake.NewClientBuilder().Build()

		_, err = reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err,
			"the run after provider1 joined must succeed")
		require.Equal(t, []metav1.Condition{applied}, conditionsOf(t, org1, "engineering"),
			"the Policy that was not Ready must become Ready once its RBAC is written, and still carry one condition only")
	})

	t.Run("list of ClusterRoles fails on two shards", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		shard1 := errors.New("shard 1 cannot be reached")
		shard2 := errors.New("shard 2 cannot be reached")
		clients := providers{"provider1": fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
				return errors.Join(shard1, shard2)
			},
		}).Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorIs(t, err, shard2,
			"the failed list must reach the caller with every error it joined, so the run is repeated")
		require.Empty(t, conditionsOf(t, org1, "engineering"),
			"no condition may be written: nothing is known about the policy when the provider workspaces could not be listed, also when the list error joins several errors as Apply's write failures do")
	})

	t.Run("second run with nothing changed", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		clients := providers{"provider1": fake.NewClientBuilder().Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)
		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})
		require.NoError(t, err, "first run, which writes the condition")
		var before pmmarketplacev1alpha1.Policy
		require.NoError(t, org1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "engineering"}, &before),
			"reading the Policy after the first run")
		require.Len(t, before.Status.Conditions, 1, "the first run must have written the condition")

		_, err = reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.NoError(t, err,
			"a second run with nothing changed must succeed")
		var after pmmarketplacev1alpha1.Policy
		require.NoError(t, org1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "engineering"}, &after),
			"reading the Policy after the second run")
		require.Equal(t, before.ResourceVersion, after.ResourceVersion,
			"the status must not be written again when the condition is already as it should be, or every write would lead to the next run")
	})

	t.Run("status update refused for one of two policies", func(t *testing.T) {
		refused := errors.New("the API server refused to update the status")
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy(), sales.DeepCopy()).WithInterceptorFuncs(interceptor.Funcs{
			SubResourceUpdate: func(ctx context.Context, cl ctrlruntimeclient.Client, subResource string, object ctrlruntimeclient.Object, opts ...ctrlruntimeclient.SubResourceUpdateOption) error {
				if object.GetName() == "engineering" {
					return refused
				}
				return cl.SubResource(subResource).Update(ctx, object, opts...)
			},
		}).Build()
		orgs := tenants{"org1": org1}
		clients := providers{"provider1": fake.NewClientBuilder().Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorIs(t, err, refused,
			"the status that could not be written must reach the caller, so the run is repeated")
		require.ErrorContains(t, err, "engineering",
			"the returned error must name the Policy whose status could not be written")
		require.Equal(t, []metav1.Condition{applied}, conditionsOf(t, org1, "sales"),
			"the other policy must still get its condition: one refused status update does not end the run")
	})

	t.Run("no client for the workspace of the policy", func(t *testing.T) {
		org1 := orgWorkspace(scheme, org.DeepCopy(), engineering.DeepCopy()).Build()
		orgs := tenants{"org1": org1}
		clients := providers{"provider1": fake.NewClientBuilder().Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, tenants{}.client)

		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorContains(t, err, "org1",
			"the workspace whose Policy could not get its condition must be named in the returned error, so the run is repeated")
	})

	t.Run("export dropped, delete refused: policy stays ready", func(t *testing.T) {
		both := engineering.DeepCopy()
		both.Spec.Rules[0].Exports = append(both.Spec.Rules[0].Exports, pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "catalog"})
		org1 := orgWorkspace(scheme, org.DeepCopy(), both).Build()
		orgs := tenants{"org1": org1}
		refused := errors.New("the API server refused the delete")
		clients := providers{"provider1": fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.DeleteOption) error {
				return refused
			},
		}).Build()}
		reconciler := policy.NewReconciler(orgs, orgs, clients, clients.client, orgs.client)
		_, err := reconciler.Reconcile(t.Context(), mcreconcile.Request{})
		require.NoError(t, err, "first run, while the policy names offer and catalog")
		var stored pmmarketplacev1alpha1.Policy
		require.NoError(t, org1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "engineering"}, &stored),
			"reading the Policy")
		stored.Spec.Rules[0].Exports = stored.Spec.Rules[0].Exports[:1]
		require.NoError(t, org1.Update(t.Context(), &stored), "taking catalog out of the Policy")

		_, err = reconciler.Reconcile(t.Context(), mcreconcile.Request{})

		require.ErrorIs(t, err, refused,
			"the failed delete of the objects for catalog must reach the caller, so the run is repeated")
		found := conditionsOf(t, org1, "engineering")
		require.Len(t, found, 1,
			"the Policy must carry one condition")
		require.Equal(t, "Applied", found[0].Reason,
			"the Policy must stay Ready: a failed delete is not reported on the Policy, and what it asks for now is in place")
	})
}
