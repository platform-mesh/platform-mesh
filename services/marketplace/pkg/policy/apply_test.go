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
	"fmt"
	"maps"
	"testing"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/marketplace/pkg/policy"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

type providers map[string]ctrlruntimeclient.Client

func (p providers) client(_ context.Context, cluster string) (ctrlruntimeclient.Client, error) {
	cl, ok := p[cluster]
	if !ok {
		return nil, fmt.Errorf("provider workspace %s does not bind the provider export", cluster)
	}
	return cl, nil
}

func (p providers) List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
	var all []runtime.Object
	for cluster, cl := range p {
		part, ok := list.DeepCopyObject().(ctrlruntimeclient.ObjectList)
		if !ok {
			return fmt.Errorf("%T is not a list", list)
		}
		if err := cl.List(ctx, part, opts...); err != nil {
			return err
		}
		err := meta.EachListItem(part, func(object runtime.Object) error {
			accessor, err := meta.Accessor(object)
			if err != nil {
				return err
			}
			annotations := map[string]string{"kcp.io/cluster": cluster}
			maps.Copy(annotations, accessor.GetAnnotations())
			accessor.SetAnnotations(annotations)
			all = append(all, object)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return meta.SetList(list, all)
}

func resourceVersionsIn(t *testing.T, cl ctrlruntimeclient.Client) map[string]string {
	t.Helper()
	var roles rbacv1.ClusterRoleList
	require.NoError(t, cl.List(t.Context(), &roles), "listing the ClusterRoles of a provider workspace")
	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, cl.List(t.Context(), &bindings), "listing the ClusterRoleBindings of a provider workspace")
	versions := map[string]string{}
	for _, role := range roles.Items {
		versions["ClusterRole "+role.Name] = role.ResourceVersion
	}
	for _, binding := range bindings.Items {
		versions["ClusterRoleBinding "+binding.Name] = binding.ResourceVersion
	}
	return versions
}

func objectsIn(t *testing.T, cl ctrlruntimeclient.Client) policy.Objects {
	t.Helper()
	var roles rbacv1.ClusterRoleList
	require.NoError(t, cl.List(t.Context(), &roles), "listing the ClusterRoles of a provider workspace")
	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, cl.List(t.Context(), &bindings), "listing the ClusterRoleBindings of a provider workspace")
	for i := range roles.Items {
		roles.Items[i].ResourceVersion = ""
	}
	for i := range bindings.Items {
		bindings.Items[i].ResourceVersion = ""
	}
	return policy.Objects{ClusterRoles: roles.Items, ClusterRoleBindings: bindings.Items}
}

func TestApply(t *testing.T) {
	workspaces := []policy.Workspace{
		{Cluster: "org1", Path: "root:orgs:acme"},
		{Cluster: "team1", Path: "root:orgs:acme:team-a"},
	}

	t.Run("ObjectsMissingInOneProvider_CreatesThem", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "creating the objects of one policy in an empty provider workspace")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found, "provider1 must hold the ClusterRole and the ClusterRoleBinding the policy asks for")
	})

	t.Run("ObjectsMissingInTwoProviders_CreatesThemInEach", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider2", Name: "catalog"},
					},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "creating the objects of one policy in two empty provider workspaces")
		found1 := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found1, "provider1 must hold the objects for its export offer and nothing for catalog")
		found2 := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found2, "provider2 must hold the objects for its export catalog and nothing for offer")
	})

	t.Run("PolicyNamesMoreWorkspacesThanBefore_UpdatesClusterRoleBinding", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)), "first run, while the policy names the org workspace only")
		policies[0].Spec.Subjects[0].Path = "root:orgs:acme:*"
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "second run, after the policy was changed to name the org and every workspace under it")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found, "the ClusterRoleBinding in provider1 must name the org and the team workspace")
	})

	t.Run("ClusterRoleChangedInProvider_RestoresIt", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, rbac), "first run, creating the objects")
		var role rbacv1.ClusterRole
		require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &role), "reading the ClusterRole the first run created")
		role.Rules[0].ResourceNames = nil
		require.NoError(t, provider1.Update(t.Context(), &role), "changing the ClusterRole to allow the bind on every export")

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "second run, after the ClusterRole was changed in the provider workspace")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found, "the ClusterRole in provider1 must allow the bind on offer only again")
	})

	t.Run("ObjectsAlreadyAsThePolicyAsks_LeavesThemAlone", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, rbac), "first run, creating the objects")
		before := resourceVersionsIn(t, provider1)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "second run with the same policy")
		after := resourceVersionsIn(t, provider1)
		require.Equal(t, before, after, "objects that already are as the policy asks must not be written again")
	})

	t.Run("PolicyNoLongerNamesAnExport_DeletesTheObjectsForIt", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider1", Name: "catalog"},
					},
				}},
			},
		}}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)), "first run, while the policy names offer and catalog")
		policies[0].Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}}
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "second run, after catalog was taken out of the policy")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found, "provider1 must hold the objects for offer and none for catalog")
	})

	t.Run("PolicyDeleted_DeletesItsObjectsInAProviderNoPolicyNames", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)), "first run, while the policy exists")
		rbac := policy.RBAC(nil, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "second run, after the only policy was deleted")
		found := objectsIn(t, provider1)
		require.Empty(t, found.ClusterRoles, "provider1 must not keep the ClusterRole of a policy that is gone")
		require.Empty(t, found.ClusterRoleBindings, "provider1 must not keep the ClusterRoleBinding of a policy that is gone")
	})

	t.Run("ObjectsWithoutTheMarketplaceLabel_NeverTouched", func(t *testing.T) {
		provider1 := fake.NewClientBuilder().WithObjects(
			&rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{Name: "offer-admin"},
				Rules: []rbacv1.PolicyRule{{
					APIGroups: []string{"apis.kcp.io"},
					Resources: []string{"apiexports"},
					Verbs:     []string{"*"},
				}},
			},
			&rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: "offer-admin"},
				Subjects:   []rbacv1.Subject{{APIGroup: "rbac.authorization.k8s.io", Kind: "User", Name: "alice"}},
				RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "offer-admin"},
			},
		).Build()
		clients := providers{"provider1": provider1}
		before := objectsIn(t, provider1)
		rbac := policy.RBAC(nil, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "a run without policies over a provider workspace that holds its own RBAC")
		after := objectsIn(t, provider1)
		require.Equal(t, before, after, "the provider's own ClusterRole and ClusterRoleBinding must stay as they are")
	})

	t.Run("ClusterRoleOfAWantedNameWithoutTheMarketplaceLabel_NotOverwrittenAndReported", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().WithObjects(
			&rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{Name: "marketplace:org1:engineering:offer"},
				Rules: []rbacv1.PolicyRule{{
					APIGroups: []string{"*"},
					Resources: []string{"*"},
					Verbs:     []string{"*"},
				}},
			},
		).Build()
		clients := providers{"provider1": provider1}
		before := objectsIn(t, provider1)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.Error(t, err, "a ClusterRole of the wanted name that the marketplace did not write must be reported")
		after := objectsIn(t, provider1)
		require.Equal(t, before.ClusterRoles, after.ClusterRoles, "a ClusterRole the marketplace did not write must not be overwritten")
	})

	t.Run("ProviderCannotBeReached_ReportedAndTheOtherProviderStillWritten", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider2", Name: "catalog"},
					},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider2": provider2}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.ErrorContains(t, err, "provider1", "the provider workspace that does not bind the provider export must be reported")
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found, "provider2 must hold its objects although provider1 could not be reached")
	})

	t.Run("ClusterRoleCannotBeWritten_SkipsItsClusterRoleBindingAndWritesTheOthers", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider1", Name: "catalog"},
					},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().WithObjects(
			&rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{Name: "marketplace:org1:engineering:offer"},
				Rules: []rbacv1.PolicyRule{{
					APIGroups: []string{"*"},
					Resources: []string{"*"},
					Verbs:     []string{"*"},
				}},
			},
		).Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.Error(t, err, "the ClusterRole for offer exists without the marketplace's label and must be reported")
		found := objectsIn(t, provider1)
		names := map[string][]string{}
		for _, role := range found.ClusterRoles {
			names["ClusterRole"] = append(names["ClusterRole"], role.Name)
		}
		for _, binding := range found.ClusterRoleBindings {
			names["ClusterRoleBinding"] = append(names["ClusterRoleBinding"], binding.Name)
		}
		expected := map[string][]string{
			"ClusterRole":        {"marketplace:org1:engineering:catalog", "marketplace:org1:engineering:offer"},
			"ClusterRoleBinding": {"marketplace:org1:engineering:catalog"},
		}
		require.Equal(t, expected, names, "catalog must get its ClusterRole and ClusterRoleBinding; no ClusterRoleBinding may point at the ClusterRole for offer, which the marketplace did not write")
	})

	t.Run("APIServerRefusesACreate_ErrorIsReturned", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		refused := apierrors.NewForbidden(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "clusterroles"}, "marketplace:org1:engineering:offer", errors.New("the permission claim was not accepted"))
		provider1 := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
				return refused
			},
		}).Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.ErrorIs(t, err, refused, "what the API server answered to the create must reach the caller")
	})

	t.Run("ClusterRoleBindingChangedSinceItWasListed_ConflictIsReturnedAndTheOtherProviderStillWritten", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		listed := providers{"provider1": fake.NewClientBuilder().Build()}
		require.NoError(t, policy.Apply(t.Context(), listed, listed.client, policy.RBAC(policies, workspaces)), "what the list shows: the objects as the first run wrote them")
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)), "what provider1 holds: the same objects")
		var binding rbacv1.ClusterRoleBinding
		require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &binding), "reading the ClusterRoleBinding in provider1")
		binding.Subjects = nil
		require.NoError(t, provider1.Update(t.Context(), &binding), "changing the ClusterRoleBinding in provider1 after it was listed")
		policies[0].Spec.Subjects[0].Path = "root:orgs:acme:*"
		policies[0].Spec.Rules[0].Exports = append(policies[0].Spec.Rules[0].Exports, pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "catalog"})
		rbac := policy.RBAC(policies, workspaces)
		provider2 := fake.NewClientBuilder().Build()
		clients["provider2"] = provider2

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.True(t, apierrors.IsConflict(err), "the update must carry the resourceVersion that was listed and so be refused as a conflict, got: %v", err)
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found, "provider2 must hold its objects although the update in provider1 was refused")
	})

	t.Run("ClusterRoleChangedSinceItWasListed_ConflictIsReturnedAndItsClusterRoleBindingHeldBack", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider2", Name: "catalog"},
					},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		widened := rbac["provider1"].ClusterRoles[0].DeepCopy()
		widened.Rules[0].ResourceNames = nil
		listed := providers{"provider1": fake.NewClientBuilder().WithObjects(widened.DeepCopy()).Build()}
		provider1 := fake.NewClientBuilder().WithObjects(widened.DeepCopy()).Build()
		var role rbacv1.ClusterRole
		require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &role), "reading the ClusterRole in provider1")
		role.Rules[0].Verbs = []string{"*"}
		require.NoError(t, provider1.Update(t.Context(), &role), "changing the ClusterRole in provider1 after it was listed")
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.True(t, apierrors.IsConflict(err), "the update must carry the resourceVersion that was listed and so be refused as a conflict, got: %v", err)
		found1 := objectsIn(t, provider1)
		require.Empty(t, found1.ClusterRoleBindings, "the ClusterRoleBinding for offer must wait until its ClusterRole could be written")
		found2 := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found2, "provider2 must hold its objects although the update in provider1 was refused")
	})

	t.Run("ClusterRoleBindingCannotBeCreated_ReportedAndTheOtherProviderStillWritten", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider2", Name: "catalog"},
					},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		refused := errors.New("the API server refused to create the ClusterRoleBinding")
		provider1 := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, object ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
				if _, ok := object.(*rbacv1.ClusterRoleBinding); ok {
					return refused
				}
				return cl.Create(ctx, object, opts...)
			},
		}).Build()
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.ErrorIs(t, err, refused, "what the API server answered to the create of the ClusterRoleBinding must reach the caller")
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found, "provider2 must hold its objects although the create in provider1 was refused")
	})

	t.Run("ObjectsCannotBeDeleted_ReportedAndTheOtherProviderStillWritten", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		refusedRole := errors.New("the API server refused to delete the ClusterRole")
		refusedBinding := errors.New("the API server refused to delete the ClusterRoleBinding")
		provider1 := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Delete: func(_ context.Context, _ ctrlruntimeclient.WithWatch, object ctrlruntimeclient.Object, _ ...ctrlruntimeclient.DeleteOption) error {
				if _, ok := object.(*rbacv1.ClusterRoleBinding); ok {
					return refusedBinding
				}
				return refusedRole
			},
		}).Build()
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)), "first run, while the policy names offer in provider1")
		policies[0].Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider2", Name: "catalog"}}
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.ErrorIs(t, err, refusedBinding, "what the API server answered to the delete of the ClusterRoleBinding must reach the caller")
		require.ErrorIs(t, err, refusedRole, "what the API server answered to the delete of the ClusterRole must reach the caller")
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found, "provider2 must hold its objects although the deletes in provider1 were refused")
	})

	t.Run("ExportOfSameNameInTwoProviders_DeletesOnlyWhereThePolicyNoLongerNamesIt", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs: []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{
						{Cluster: "provider1", Name: "offer"},
						{Cluster: "provider2", Name: "offer"},
					},
				}},
			},
		}}
		provider1 := fake.NewClientBuilder().Build()
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)), "first run, while the policy names offer in both provider workspaces")
		policies[0].Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}}
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err, "second run, after offer of provider2 was taken out of the policy")
		found1 := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found1, "provider1 must keep the objects for its export offer")
		found2 := objectsIn(t, provider2)
		require.Empty(t, found2.ClusterRoles, "provider2 must not keep the ClusterRole for its export offer")
		require.Empty(t, found2.ClusterRoleBindings, "provider2 must not keep the ClusterRoleBinding for its export offer")
	})

	t.Run("ObjectsAlreadyGoneWhenDeleted_NoError", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		listed := providers{"provider1": fake.NewClientBuilder().Build()}
		require.NoError(t, policy.Apply(t.Context(), listed, listed.client, policy.RBAC(policies, workspaces)), "what the list shows: the objects of a policy")
		clients := providers{"provider1": fake.NewClientBuilder().Build()}
		rbac := policy.RBAC(nil, workspaces)

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.NoError(t, err, "deleting objects that provider1 no longer holds")
	})

	t.Run("ListOfClusterRolesFails_NothingIsWritten", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		unreachable := errors.New("the virtual workspace of the provider export cannot be reached")
		lister := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
				if _, ok := list.(*rbacv1.ClusterRoleList); ok {
					return unreachable
				}
				return cl.List(ctx, list, opts...)
			},
		}).Build()
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), lister, clients.client, rbac)

		require.ErrorIs(t, err, unreachable, "the failed list must reach the caller")
		found := objectsIn(t, provider1)
		require.Empty(t, found.ClusterRoles, "no ClusterRole may be written when it is unknown what the provider workspaces hold")
		require.Empty(t, found.ClusterRoleBindings, "no ClusterRoleBinding may be written when it is unknown what the provider workspaces hold")
	})

	t.Run("ListOfClusterRoleBindingsFails_NothingIsWritten", func(t *testing.T) {
		policies := []pmmarketplacev1alpha1.Policy{{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "engineering",
				Annotations: map[string]string{"kcp.io/cluster": "org1"},
			},
			Spec: pmmarketplacev1alpha1.PolicySpec{
				Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
				Rules: []pmmarketplacev1alpha1.Rule{{
					Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
					Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}},
				}},
			},
		}}
		rbac := policy.RBAC(policies, workspaces)
		unreachable := errors.New("the virtual workspace of the provider export cannot be reached")
		lister := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
				if _, ok := list.(*rbacv1.ClusterRoleBindingList); ok {
					return unreachable
				}
				return cl.List(ctx, list, opts...)
			},
		}).Build()
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), lister, clients.client, rbac)

		require.ErrorIs(t, err, unreachable, "the failed list must reach the caller")
		found := objectsIn(t, provider1)
		require.Empty(t, found.ClusterRoles, "no ClusterRole may be written when it is unknown what the provider workspaces hold")
		require.Empty(t, found.ClusterRoleBindings, "no ClusterRoleBinding may be written when it is unknown what the provider workspaces hold")
	})
}
