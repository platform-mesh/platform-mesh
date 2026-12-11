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
		delete(roles.Items[i].Annotations, "kcp.io/cluster")
	}
	for i := range bindings.Items {
		bindings.Items[i].ResourceVersion = ""
		delete(bindings.Items[i].Annotations, "kcp.io/cluster")
	}
	return policy.Objects{ClusterRoles: roles.Items, ClusterRoleBindings: bindings.Items}
}

func makePolicy(exports ...pmmarketplacev1alpha1.ExportReference) []pmmarketplacev1alpha1.Policy {
	return []pmmarketplacev1alpha1.Policy{{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "engineering",
			Annotations: map[string]string{"kcp.io/cluster": "org1"},
		},
		Spec: pmmarketplacev1alpha1.PolicySpec{
			Subjects: []pmmarketplacev1alpha1.Subject{{Path: "root:orgs:acme"}},
			Rules: []pmmarketplacev1alpha1.Rule{{
				Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
				Exports: exports,
			}},
		},
	}}
}

func TestApply(t *testing.T) {
	workspaces := []policy.Workspace{
		{Cluster: "org1", Path: "root:orgs:acme"},
		{Cluster: "team1", Path: "root:orgs:acme:team-a"},
	}

	t.Run("empty provider workspace", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"creating the objects of one policy in an empty provider workspace must succeed")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found,
			"the missing objects must be created: provider1 must hold the ClusterRole and the ClusterRoleBinding the policy asks for")
	})

	t.Run("two empty provider workspaces", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "catalog"},
		)
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"creating the objects of one policy in two empty provider workspaces must succeed")
		found1 := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found1,
			"the objects must be created in each provider: provider1 must hold those for its export offer and nothing for catalog")
		found2 := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found2,
			"the objects must be created in each provider: provider2 must hold those for its export catalog and nothing for offer")
	})

	t.Run("policy widened to more workspaces", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)),
			"first run, while the policy names the org workspace only")
		policies[0].Spec.Subjects[0].Path = "root:orgs:acme:*"
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after the policy was changed to name the org and every workspace under it must succeed")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found,
			"the ClusterRoleBinding in provider1 must be updated: it names the org and the team workspace")
	})

	t.Run("ClusterRole changed in the provider workspace", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, rbac), "first run, creating the objects")
		var role rbacv1.ClusterRole
		require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &role),
			"reading the ClusterRole the first run created")
		role.Rules[0].ResourceNames = nil
		require.NoError(t, provider1.Update(t.Context(), &role), "changing the ClusterRole to allow the bind on every export")

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after the ClusterRole was changed in the provider workspace must succeed")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found,
			"the ClusterRole in provider1 must be restored: it allows the bind on offer only again")
	})

	t.Run("ClusterRoleBinding annotated by kcp, then changed", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, rbac), "first run, creating the objects")
		key := ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}
		var binding rbacv1.ClusterRoleBinding
		require.NoError(t, provider1.Get(t.Context(), key, &binding), "reading the ClusterRoleBinding the first run created")
		metav1.SetMetaDataAnnotation(&binding.ObjectMeta, "internal.kcp.io/replicate", "apis.kcp.io")
		binding.Subjects = nil
		require.NoError(t, provider1.Update(t.Context(), &binding), "adding the annotation kcp adds and removing the subjects")

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after the ClusterRoleBinding lost its subjects must succeed")
		var found rbacv1.ClusterRoleBinding
		require.NoError(t, provider1.Get(t.Context(), key, &found),
			"reading the ClusterRoleBinding after the second run")
		require.Equal(t, rbac["provider1"].ClusterRoleBindings[0].Subjects, found.Subjects,
			"the ClusterRoleBinding must be restored: it names the org workspace again")
		require.Equal(t, "apis.kcp.io", found.Annotations["internal.kcp.io/replicate"],
			"the update must keep the annotation kcp put on the object: kcp refuses an update that removes it")
	})

	t.Run("ClusterRole annotated by kcp, then changed", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, rbac), "first run, creating the objects")
		key := ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}
		var role rbacv1.ClusterRole
		require.NoError(t, provider1.Get(t.Context(), key, &role), "reading the ClusterRole the first run created")
		metav1.SetMetaDataAnnotation(&role.ObjectMeta, "internal.kcp.io/replicate", "apis.kcp.io")
		role.Rules[0].ResourceNames = nil
		require.NoError(t, provider1.Update(t.Context(), &role),
			"adding the annotation kcp adds and allowing the bind on every export")

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after the ClusterRole was changed in the provider workspace must succeed")
		var found rbacv1.ClusterRole
		require.NoError(t, provider1.Get(t.Context(), key, &found),
			"reading the ClusterRole after the second run")
		require.Equal(t, rbac["provider1"].ClusterRoles[0].Rules, found.Rules,
			"the ClusterRole must be restored: it allows the bind on offer only again")
		require.Equal(t, "apis.kcp.io", found.Annotations["internal.kcp.io/replicate"],
			"the update must keep the annotation kcp put on the object: kcp refuses an update that removes it")
	})

	t.Run("second run with nothing changed", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		rbac := policy.RBAC(policies, workspaces)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, rbac), "first run, creating the objects")
		before := resourceVersionsIn(t, provider1)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"a second run with the same policy must succeed")
		after := resourceVersionsIn(t, provider1)
		require.Equal(t, before, after,
			"objects that already are as the policy asks must be left alone: no resourceVersion may change")
	})

	t.Run("export taken out of the policy", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "catalog"},
		)
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)),
			"first run, while the policy names offer and catalog")
		policies[0].Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}}
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after catalog was taken out of the policy must succeed")
		found := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found,
			"the objects for catalog must be deleted: provider1 must hold the objects for offer and none for catalog")
	})

	t.Run("only policy deleted", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)),
			"first run, while the policy exists")
		rbac := policy.RBAC(nil, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after the only policy was deleted must succeed")
		found := objectsIn(t, provider1)
		require.Empty(t, found.ClusterRoles,
			"provider1 must not keep the ClusterRole of a policy that is gone, also when no policy names provider1 any more")
		require.Empty(t, found.ClusterRoleBindings,
			"provider1 must not keep the ClusterRoleBinding of a policy that is gone, also when no policy names provider1 any more")
	})

	t.Run("RBAC of the provider without the marketplace label", func(t *testing.T) {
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

		require.NoError(t, err,
			"a run without policies over a provider workspace that holds its own RBAC must succeed")
		after := objectsIn(t, provider1)
		require.Equal(t, before, after,
			"objects without the marketplace's label are never touched: the provider's own ClusterRole and ClusterRoleBinding must stay as they are")
	})

	t.Run("foreign ClusterRole of a wanted name", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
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

		require.Error(t, err,
			"a ClusterRole of the wanted name that the marketplace did not write must be reported as an error")
		after := objectsIn(t, provider1)
		require.Equal(t, before.ClusterRoles, after.ClusterRoles,
			"a ClusterRole the marketplace did not write must not be overwritten")
	})

	t.Run("one of two providers does not take part", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "catalog"},
		)
		rbac := policy.RBAC(policies, workspaces)
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider2": provider2}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.EqualError(t, err,
			"getting a client for provider workspace provider1 to write ClusterRole marketplace:org1:engineering:offer: provider workspace provider1 does not bind the provider export",
			"the provider workspace that does not bind the provider export must be reported once, with the ClusterRole that could not be written")
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found,
			"the other provider must still be written: provider2 must hold its objects although provider1 could not be reached")
	})

	t.Run("provider that holds only leftover objects does not take part", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		listed := providers{"provider1": fake.NewClientBuilder().Build()}
		require.NoError(t, policy.Apply(t.Context(), listed, listed.client, policy.RBAC(policies, workspaces)),
			"what the list shows: the objects of a policy in provider1")
		clients := providers{}
		rbac := policy.RBAC(nil, workspaces)

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.ErrorContains(t, err, "provider1",
			"the provider workspace must be reported although no policy asks for anything there: its leftover objects could not be deleted")
	})

	t.Run("foreign ClusterRole of a wanted name, next to a second export", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "catalog"},
		)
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

		require.Error(t, err,
			"the ClusterRole for offer exists without the marketplace's label and must be reported as an error")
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
		require.Equal(t, expected, names,
			"catalog must get its ClusterRole and ClusterRoleBinding; no ClusterRoleBinding may point at the ClusterRole for offer, which the marketplace did not write")
	})

	t.Run("create forbidden by the API server", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		rbac := policy.RBAC(policies, workspaces)
		refused := apierrors.NewForbidden(schema.GroupResource{Group: "rbac.authorization.k8s.io", Resource: "clusterroles"}, "marketplace:org1:engineering:offer", errors.New("the permission claim was not accepted"))
		provider1 := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
			Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
				return refused
			},
		}).Build()
		clients := providers{"provider1": provider1}

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.ErrorIs(t, err, refused,
			"the error the API server answered to the create must be returned to the caller")
	})

	t.Run("ClusterRoleBinding changed since it was listed", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		listed := providers{"provider1": fake.NewClientBuilder().Build()}
		require.NoError(t, policy.Apply(t.Context(), listed, listed.client, policy.RBAC(policies, workspaces)),
			"what the list shows: the objects as the first run wrote them")
		provider1 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)),
			"what provider1 holds: the same objects")
		var binding rbacv1.ClusterRoleBinding
		require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &binding),
			"reading the ClusterRoleBinding in provider1")
		binding.Subjects = nil
		require.NoError(t, provider1.Update(t.Context(), &binding),
			"changing the ClusterRoleBinding in provider1 after it was listed")
		policies[0].Spec.Subjects[0].Path = "root:orgs:acme:*"
		policies[0].Spec.Rules[0].Exports = append(policies[0].Spec.Rules[0].Exports, pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "catalog"})
		rbac := policy.RBAC(policies, workspaces)
		provider2 := fake.NewClientBuilder().Build()
		clients["provider2"] = provider2

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.True(t, apierrors.IsConflict(err),
			"the update must carry the resourceVersion that was listed and so be refused as a conflict, got: %v", err)
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found,
			"the other provider must still be written: provider2 must hold its objects although the update in provider1 was refused")
	})

	t.Run("ClusterRole changed since it was listed", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "catalog"},
		)
		rbac := policy.RBAC(policies, workspaces)
		widened := rbac["provider1"].ClusterRoles[0].DeepCopy()
		widened.Rules[0].ResourceNames = nil
		listed := providers{"provider1": fake.NewClientBuilder().WithObjects(widened.DeepCopy()).Build()}
		provider1 := fake.NewClientBuilder().WithObjects(widened.DeepCopy()).Build()
		var role rbacv1.ClusterRole
		require.NoError(t, provider1.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "marketplace:org1:engineering:offer"}, &role),
			"reading the ClusterRole in provider1")
		role.Rules[0].Verbs = []string{"*"}
		require.NoError(t, provider1.Update(t.Context(), &role), "changing the ClusterRole in provider1 after it was listed")
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.True(t, apierrors.IsConflict(err),
			"the update must carry the resourceVersion that was listed and so be refused as a conflict, got: %v", err)
		found1 := objectsIn(t, provider1)
		require.Empty(t, found1.ClusterRoleBindings,
			"the ClusterRoleBinding for offer must be held back until its ClusterRole could be written")
		found2 := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found2,
			"the other provider must still be written: provider2 must hold its objects although the update in provider1 was refused")
	})

	t.Run("ClusterRoleBinding refused on create", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "catalog"},
		)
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

		require.ErrorIs(t, err, refused,
			"what the API server answered to the create of the ClusterRoleBinding must reach the caller")
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found,
			"the other provider must still be written: provider2 must hold its objects although the create in provider1 was refused")
	})

	t.Run("export moved to another provider, deletes refused", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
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
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)),
			"first run, while the policy names offer in provider1")
		policies[0].Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider2", Name: "catalog"}}
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.ErrorIs(t, err, refusedBinding,
			"what the API server answered to the delete of the ClusterRoleBinding must reach the caller")
		require.ErrorIs(t, err, refusedRole,
			"what the API server answered to the delete of the ClusterRole must reach the caller")
		found := objectsIn(t, provider2)
		require.Equal(t, rbac["provider2"], found,
			"the other provider must still be written: provider2 must hold its objects although the deletes in provider1 were refused")
	})

	t.Run("export of the same name in two providers, one taken out", func(t *testing.T) {
		policies := makePolicy(
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"},
			pmmarketplacev1alpha1.ExportReference{Cluster: "provider2", Name: "offer"},
		)
		provider1 := fake.NewClientBuilder().Build()
		provider2 := fake.NewClientBuilder().Build()
		clients := providers{"provider1": provider1, "provider2": provider2}
		require.NoError(t, policy.Apply(t.Context(), clients, clients.client, policy.RBAC(policies, workspaces)),
			"first run, while the policy names offer in both provider workspaces")
		policies[0].Spec.Rules[0].Exports = []pmmarketplacev1alpha1.ExportReference{{Cluster: "provider1", Name: "offer"}}
		rbac := policy.RBAC(policies, workspaces)

		err := policy.Apply(t.Context(), clients, clients.client, rbac)

		require.NoError(t, err,
			"the run after offer of provider2 was taken out of the policy must succeed")
		found1 := objectsIn(t, provider1)
		require.Equal(t, rbac["provider1"], found1,
			"objects are deleted only where the policy no longer names the export: provider1 must keep the objects for its export offer")
		found2 := objectsIn(t, provider2)
		require.Empty(t, found2.ClusterRoles,
			"provider2 must not keep the ClusterRole for its export offer")
		require.Empty(t, found2.ClusterRoleBindings,
			"provider2 must not keep the ClusterRoleBinding for its export offer")
	})

	t.Run("leftover objects already gone", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
		listed := providers{"provider1": fake.NewClientBuilder().Build()}
		require.NoError(t, policy.Apply(t.Context(), listed, listed.client, policy.RBAC(policies, workspaces)),
			"what the list shows: the objects of a policy")
		clients := providers{"provider1": fake.NewClientBuilder().Build()}
		rbac := policy.RBAC(nil, workspaces)

		err := policy.Apply(t.Context(), listed, clients.client, rbac)

		require.NoError(t, err,
			"deleting objects that provider1 no longer holds is not an error")
	})

	t.Run("list of ClusterRoles fails", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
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

		require.ErrorIs(t, err, unreachable,
			"the failed list must be returned to the caller")
		found := objectsIn(t, provider1)
		require.Empty(t, found.ClusterRoles,
			"no ClusterRole may be written when it is unknown what the provider workspaces hold")
		require.Empty(t, found.ClusterRoleBindings,
			"no ClusterRoleBinding may be written when it is unknown what the provider workspaces hold")
	})

	t.Run("list of ClusterRoleBindings fails", func(t *testing.T) {
		policies := makePolicy(pmmarketplacev1alpha1.ExportReference{Cluster: "provider1", Name: "offer"})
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

		require.ErrorIs(t, err, unreachable,
			"the failed list must be returned to the caller")
		found := objectsIn(t, provider1)
		require.Empty(t, found.ClusterRoles,
			"no ClusterRole may be written when it is unknown what the provider workspaces hold")
		require.Empty(t, found.ClusterRoleBindings,
			"no ClusterRoleBinding may be written when it is unknown what the provider workspaces hold")
	})
}
