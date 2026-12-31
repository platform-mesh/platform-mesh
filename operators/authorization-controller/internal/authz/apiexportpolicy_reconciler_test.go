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
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

func TestParseAllowExpression(t *testing.T) {
	for _, tc := range []struct {
		expr    string
		path    string
		subtree bool
		wantErr bool
	}{
		{expr: ":root:orgs:org-a", path: "root:orgs:org-a"},
		{expr: "root:orgs:org-a", path: "root:orgs:org-a"},
		{expr: ":root:orgs:org-a:team", path: "root:orgs:org-a:team"},
		{expr: ":root:orgs:*", path: "root:orgs", subtree: true},
		{expr: ":root:orgs:org-a:*", path: "root:orgs:org-a", subtree: true},
		{expr: ":root:providers:x", wantErr: true},
		{expr: ":root:orgs", wantErr: true},
		{expr: ":root:orgs:*:team", wantErr: true},
		{expr: ":root:orgs:org-*", wantErr: true},
		{expr: ":root:orgs:org-?", wantErr: true},
		{expr: ":root:orgs:a,b", wantErr: true},
		{expr: ":root:orgs:*:*", wantErr: true},
		{expr: ":root:orgs:org-a:", wantErr: true},
		{expr: ":root:orgs::team", wantErr: true},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			path, subtree, err := parseAllowExpression(tc.expr)
			if tc.wantErr {
				if !errors.Is(err, errUnsupportedCapability) {
					t.Fatalf("got %v, want UnsupportedCapability", err)
				}
				return
			}
			if err != nil || path != tc.path || subtree != tc.subtree {
				t.Fatalf("got %q %v %v, want %q %v", path, subtree, err, tc.path, tc.subtree)
			}
		})
	}
}

func info(name, path, cluster string) pmcorev1alpha1.AccountInfo {
	return pmcorev1alpha1.AccountInfo{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       pmcorev1alpha1.AccountInfoSpec{Account: pmcorev1alpha1.AccountLocation{Path: path, GeneratedClusterId: cluster}},
	}
}

func TestEligibleClusters(t *testing.T) {
	infos := []pmcorev1alpha1.AccountInfo{
		info("a", "root:orgs:org-a", "c-a"),
		info("a-team", "root:orgs:org-a:team", "c-a-team"),
		info("a-team-x", "root:orgs:org-a:team:x", "c-a-team-x"),
		info("ab", "root:orgs:org-ab", "c-ab"),
		info("b", "root:orgs:org-b", "c-b"),
		info("no-path", "", "c-nopath"),
		info("no-cluster", "root:orgs:org-a:pending", ""),
	}
	accounts := make([]pmcorev1alpha1.AccountLocation, 0, len(infos))
	for _, i := range infos {
		accounts = append(accounts, i.Spec.Account)
	}
	for _, tc := range []struct {
		name        string
		expressions []string
		want        []string
	}{
		{"exact matches one account", []string{":root:orgs:org-a"}, []string{"c-a"}},
		{"exact does not match descendants", []string{":root:orgs:org-a:team"}, []string{"c-a-team"}},
		{"subtree includes the account and its descendants", []string{":root:orgs:org-a:*"}, []string{"c-a", "c-a-team", "c-a-team-x"}},
		{"subtree does not match a sibling sharing the prefix", []string{":root:orgs:org-a:*"}, []string{"c-a", "c-a-team", "c-a-team-x"}},
		{"all organizations", []string{":root:orgs:*"}, []string{"c-a", "c-a-team", "c-a-team-x", "c-ab", "c-b"}},
		{"overlapping expressions do not duplicate", []string{":root:orgs:org-a", ":root:orgs:org-a:*", ":root:orgs:*"}, []string{"c-a", "c-a-team", "c-a-team-x", "c-ab", "c-b"}},
		{"nothing matches", []string{":root:orgs:missing"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := eligibleClusters(accounts, tc.expressions)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := eligibleClusters(accounts, []string{":root:orgs:a", ":root:orgs:*:x"}); !errors.Is(err, errUnsupportedCapability) {
		t.Fatalf("an unsupported expression must be reported, got %v", err)
	}
}

type policyFixture struct {
	t              *testing.T
	scheme         *runtime.Scheme
	source         ctrlruntimeclient.Client
	provider       ctrlruntimeclient.Client
	accounts       aggregate
	accountClients map[string]ctrlruntimeclient.Client
	policy         *apiExportPolicy
	r              APIExportPolicyReconciler
}

func newPolicyFixture(t *testing.T, expressions []string, infos ...pmcorev1alpha1.AccountInfo) *policyFixture {
	t.Helper()
	s := runtime.NewScheme()
	_ = pmcorev1alpha1.AddToScheme(s)
	_ = rbacv1.AddToScheme(s)
	require.NoError(t, kcpcorev1alpha1.AddToScheme(s))
	policy := &apiExportPolicy{ObjectMeta: metav1.ObjectMeta{Name: "provider", UID: "policy", Annotations: map[string]string{logicalcluster.AnnotationKey: "orgs"}}, Spec: pmcorev1alpha1.APIExportPolicySpec{APIExportRef: pmcorev1alpha1.APIExportRef{ClusterPath: "provider", Name: "export"}, AllowPathExpressions: expressions}}
	f := &policyFixture{t: t, scheme: s, policy: policy}
	f.source = fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(policy).WithObjects(policy).Build()
	f.provider = fake.NewClientBuilder().WithScheme(s).Build()
	f.accountClients = make(map[string]ctrlruntimeclient.Client)
	for i := range infos {
		f.addAccount(infos[i])
	}
	f.r = APIExportPolicyReconciler{
		Accounts: &f.accounts,
		Policies: f.source,
		System:   reach(map[string]ctrlruntimeclient.Client{"orgs": f.source}),
		Authorization: func(name string) (ctrlruntimeclient.Client, error) {
			if name == "provider" {
				return f.provider, nil
			}
			return nil, errors.New("unexpected workspace " + name)
		},
	}
	return f
}

func (f *policyFixture) addAccount(i pmcorev1alpha1.AccountInfo) {
	f.t.Helper()
	name := i.Name
	logical := trustedAccountWorkspace(&i)
	c := fake.NewClientBuilder().WithScheme(f.scheme).WithObjects(&i, logical).Build()
	f.accountClients[name] = c
	f.accounts.workspaces = append(f.accounts.workspaces, c)
}

func trustedAccountWorkspace(info *pmcorev1alpha1.AccountInfo) *kcpcorev1alpha1.LogicalCluster {
	cluster, path := info.Spec.Account.GeneratedClusterId, info.Spec.Account.Path
	info.Name = "account"
	info.Annotations = map[string]string{logicalcluster.AnnotationKey: cluster}
	return &kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{
		Name:        kcpcorev1alpha1.LogicalClusterName,
		Annotations: map[string]string{logicalcluster.AnnotationKey: cluster, "kcp.io/path": path},
	}}
}

func (f *policyFixture) removeAccount(name string) {
	f.t.Helper()
	require.NoError(f.t, f.accountClients[name].Delete(f.t.Context(), &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}))
}

// reconcile processes the events caused by the policy's own metadata and status updates.
func (f *policyFixture) reconcile() error {
	f.t.Helper()
	for range 6 {
		if _, err := f.r.Reconcile(f.t.Context(), policyRequest("policies/orgs", f.policy.Name)); err != nil {
			return err
		}
	}
	return nil
}

func policyRequest(cluster, name string) mcreconcile.Request {
	return mcreconcile.Request{
		ClusterName: multicluster.ClusterName(cluster),
		Request:     ctrl.Request{NamespacedName: ctrlruntimeclient.ObjectKey{Name: name}},
	}
}

// subjects returns the sorted consumer clusters the provider workspace allows to bind.
func (f *policyFixture) subjects() []string {
	f.t.Helper()
	var bindings rbacv1.ClusterRoleBindingList
	if err := f.provider.List(context.Background(), &bindings); err != nil {
		f.t.Fatal(err)
	}
	var clusters []string
	for _, b := range bindings.Items {
		for _, s := range b.Subjects {
			clusters = append(clusters, s.Name)
		}
	}
	slices.Sort(clusters)
	return clusters
}

func TestPolicyGrantsBindToSubtree(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:org-a:*"},
		info("a", "root:orgs:org-a", "c-a"),
		info("a-team", "root:orgs:org-a:team", "c-a-team"),
		info("b", "root:orgs:org-b", "c-b"))
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-a", "system:cluster:c-a-team"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	var role rbacv1.ClusterRole
	if err := f.provider.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "platform-mesh:apiexportpolicy:policy"}, &role); err != nil {
		t.Fatal(err)
	}
	if len(role.Rules) != 1 || !slices.Equal(role.Rules[0].Verbs, []string{"bind"}) || !slices.Equal(role.Rules[0].ResourceNames, []string{"export"}) || !slices.Equal(role.Rules[0].Resources, []string{"apiexports"}) {
		t.Fatalf("role must allow only bind on the named export, got %+v", role.Rules)
	}
	// The authorization export claims only labelled RBAC objects.
	var bindings rbacv1.ClusterRoleBindingList
	if err := f.provider.List(context.Background(), &bindings); err != nil {
		t.Fatal(err)
	}
	for _, labels := range append([]map[string]string{role.Labels}, func() (l []map[string]string) {
		for _, b := range bindings.Items {
			l = append(l, b.Labels)
		}
		return l
	}()...) {
		if labels[pmauthorization.ManagedLabel] != "true" || labels[pmauthorization.PolicyLabel] != "policy" {
			t.Fatalf("managed object lacks the managed or policy label: %v", labels)
		}
	}

	// A new account under the prefix becomes eligible without a spec change.
	f.addAccount(info("a-new", "root:orgs:org-a:new", "c-a-new"))
	f.addAccount(info("c", "root:orgs:org-c", "c-c"))
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-a", "system:cluster:c-a-new", "system:cluster:c-a-team"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// A deleted account loses eligibility, also when it was the last in its bucket.
	f.removeAccount("a-new")
	f.removeAccount("a-team")
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-a"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// Narrowing the spec removes the accounts it no longer matches.
	if err := f.source.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: f.policy.Name}, f.policy); err != nil {
		t.Fatal(err)
	}
	f.policy.Spec.AllowPathExpressions = []string{":root:orgs:org-b"}
	if err := f.source.Update(context.Background(), f.policy); err != nil {
		t.Fatal(err)
	}
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-b"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPolicyUsesTrustedWorkspaceIdentity(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:allowed"},
		info("allowed", "root:orgs:allowed", "c-allowed"), info("outside", "root:orgs:outside", "c-outside"))
	c := f.accountClients["outside"]
	claimed := info("extra", "root:orgs:allowed", "c-extra")
	require.NoError(t, c.Create(t.Context(), &claimed))
	var canonical pmcorev1alpha1.AccountInfo
	require.NoError(t, c.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "account"}, &canonical))
	canonical.Spec.Account = claimed.Spec.Account
	require.NoError(t, c.Update(t.Context(), &canonical))

	require.NoError(t, f.reconcile())
	require.Equal(t, []string{"system:cluster:c-allowed"}, f.subjects())

	require.NoError(t, c.Delete(t.Context(), &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{Name: kcpcorev1alpha1.LogicalClusterName},
	}))
	require.ErrorContains(t, f.reconcile(), "waiting for trusted metadata")
	require.Equal(t, []string{"system:cluster:c-allowed"}, f.subjects())
}

func TestPolicyBucketsStayBounded(t *testing.T) {
	infos := make([]pmcorev1alpha1.AccountInfo, 0, 200)
	for i := range 200 {
		id := "cluster-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		infos = append(infos, info(id, "root:orgs:"+id, id))
	}
	f := newPolicyFixture(t, []string{":root:orgs:*"}, infos...)
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	var bindings rbacv1.ClusterRoleBindingList
	if err := f.provider.List(context.Background(), &bindings); err != nil {
		t.Fatal(err)
	}
	if len(bindings.Items) == 0 || len(bindings.Items) > 16 {
		t.Fatalf("got %d bindings, want between 1 and 16", len(bindings.Items))
	}
	if got := len(f.subjects()); got != 200 {
		t.Fatalf("got %d subjects, want 200", got)
	}
}

func TestPolicyEmptyListingDoesNotRevoke(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:*"}, info("a", "root:orgs:org-a", "c-a"))
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	// The cache has not synced after a restart: the listing is empty.
	f.removeAccount("a")
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-a"}; !slices.Equal(got, want) {
		t.Fatalf("an empty listing revoked eligibility: got %v, want %v", got, want)
	}
}

func TestPolicyReportsReconciliationFailures(t *testing.T) {
	unavailable := errors.New("provider unavailable")
	for _, tc := range []struct {
		name, reason             string
		expressions              []string
		providerError, wantError error
		wantRequeue              time.Duration
	}{
		{name: "provider error is returned for retry", expressions: []string{":root:orgs:*"}, reason: "ReconciliationFailed", providerError: unavailable, wantError: unavailable},
		{name: "provider workspace has yet to bind the export", expressions: []string{":root:orgs:*"}, reason: "ReconciliationFailed", providerError: multicluster.ErrClusterNotFound, wantRequeue: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPolicyFixture(t, tc.expressions, info("a", "root:orgs:org-a", "c-a"))
			f.r.Authorization = func(string) (ctrlruntimeclient.Client, error) {
				return nil, tc.providerError
			}
			request := policyRequest("policies/orgs", f.policy.Name)
			// Persist the reference before evaluating the policy and add the
			// finalizer before attempting RBAC writes.
			_, err := f.r.Reconcile(t.Context(), request)
			require.NoError(t, err)
			_, err = f.r.Reconcile(t.Context(), request)
			require.NoError(t, err)
			result, err := f.r.Reconcile(t.Context(), request)
			require.ErrorIs(t, err, tc.wantError)
			require.Equal(t, ctrl.Result{RequeueAfter: tc.wantRequeue}, result)
			require.NoError(t, f.source.Get(t.Context(), request.NamespacedName, f.policy))
			condition := meta.FindStatusCondition(f.policy.Status.Conditions, "Reconciled")
			require.NotNil(t, condition)
			require.Equal(t, metav1.ConditionFalse, condition.Status)
			require.Equal(t, tc.reason, condition.Reason)
			require.Equal(t, f.policy.Generation, condition.ObservedGeneration)
			require.Empty(t, f.subjects())
		})
	}
}

// An unsupported expression grants nothing and is reported, and does not keep
// access alive that the same edit removed.
func TestPolicyWithUnsupportedExpression(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:org-a", ":root:orgs:org-b"},
		info("a", "root:orgs:org-a", "c-a"), info("b", "root:orgs:org-b", "c-b"))
	require.NoError(t, f.reconcile())
	require.Equal(t, []string{"system:cluster:c-a", "system:cluster:c-b"}, f.subjects())

	key := ctrlruntimeclient.ObjectKey{Name: f.policy.Name}
	for _, tc := range []struct {
		expressions, managed, subjects []string
	}{
		{[]string{":root:orgs:org-a", ":root:orgs:*:team"}, []string{":root:orgs:org-a"}, []string{"system:cluster:c-a"}},
		{[]string{":root:orgs:*:team"}, nil, nil},
	} {
		require.NoError(t, f.source.Get(t.Context(), key, f.policy))
		f.policy.Spec.AllowPathExpressions = tc.expressions
		require.NoError(t, f.source.Update(t.Context(), f.policy))
		require.NoError(t, f.reconcile(), "it is not retried")
		require.Equal(t, tc.subjects, f.subjects())

		require.NoError(t, f.source.Get(t.Context(), key, f.policy))
		require.Equal(t, tc.managed, f.policy.Status.ManagedAllowExpressions)
		condition := meta.FindStatusCondition(f.policy.Status.Conditions, "Reconciled")
		require.NotNil(t, condition)
		require.Equal(t, metav1.ConditionFalse, condition.Status)
		require.Equal(t, "UnsupportedCapability", condition.Reason)
		require.Contains(t, condition.Message, ":root:orgs:*:team")

		// Nothing changes any more, so no event triggers another run.
		version := f.policy.ResourceVersion
		require.NoError(t, f.reconcile())
		require.NoError(t, f.source.Get(t.Context(), key, f.policy))
		require.Equal(t, version, f.policy.ResourceVersion)
	}
}

func TestPolicyDeletionRemovesRBAC(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:*"},
		info("a", "root:orgs:org-a", "c-a"),
		info("b", "root:orgs:org-b", "c-b"))
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	// Another policy's bindings must survive.
	other := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "platform-mesh:apiexportpolicy:other:0", Labels: map[string]string{pmauthorization.PolicyLabel: "other"}}}
	if err := f.provider.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	// The accounts are gone before the policy is: cleanup cannot depend on them.
	f.removeAccount("a")
	f.removeAccount("b")
	if err := f.source.Delete(context.Background(), f.policy); err != nil {
		t.Fatal(err)
	}
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	var bindings rbacv1.ClusterRoleBindingList
	if err := f.provider.List(context.Background(), &bindings); err != nil {
		t.Fatal(err)
	}
	if len(bindings.Items) != 1 || bindings.Items[0].Name != other.Name {
		t.Fatalf("deletion must remove exactly this policy's bindings, left %v", bindings.Items)
	}
	var roles rbacv1.ClusterRoleList
	if err := f.provider.List(context.Background(), &roles); err != nil {
		t.Fatal(err)
	}
	if len(roles.Items) != 0 {
		t.Fatalf("deletion left roles behind: %v", roles.Items)
	}
	if err := f.source.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: f.policy.Name}, f.policy); err == nil {
		t.Fatal("finalizer was not released")
	}
}

func TestPolicyExportChangeRemovesPreviousRBAC(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:*"}, info("a", "root:orgs:org-a", "c-a"))
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	if err := f.source.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: f.policy.Name}, f.policy); err != nil {
		t.Fatal(err)
	}
	f.policy.Spec.APIExportRef.ClusterPath = "provider"
	f.policy.Spec.APIExportRef.Name = "renamed"
	if err := f.source.Update(context.Background(), f.policy); err != nil {
		t.Fatal(err)
	}
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := f.provider.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "platform-mesh:apiexportpolicy:policy"}, &role); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(role.Rules[0].ResourceNames, []string{"renamed"}) {
		t.Fatalf("role still names the previous export: %+v", role.Rules)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-a"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAccountInfoEventEnqueuesPoliciesInTheirWorkspaces(t *testing.T) {
	s := testScheme(t)
	require.NoError(t, kcpcorev1alpha1.AddToScheme(s))
	policy := func(cluster string) *apiExportPolicy {
		return &apiExportPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "provider", UID: types.UID("policy-" + cluster), Annotations: map[string]string{"kcp.io/cluster": cluster}},
			Spec:       pmcorev1alpha1.APIExportPolicySpec{APIExportRef: pmcorev1alpha1.APIExportRef{ClusterPath: "provider", Name: "export"}, AllowPathExpressions: []string{":root:orgs:*"}},
		}
	}
	workspace := func(cluster string) ctrlruntimeclient.Client {
		p := policy(cluster)
		return fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(p).WithObjects(p).Build()
	}
	orgs, other := workspace("orgs"), workspace("other")
	provider := fake.NewClientBuilder().WithScheme(s).Build()
	account := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "a"}, Spec: pmcorev1alpha1.AccountInfoSpec{Account: pmcorev1alpha1.AccountLocation{Path: "root:orgs:a", GeneratedClusterId: "c-a"}}}
	logical := trustedAccountWorkspace(account)
	r := APIExportPolicyReconciler{
		Accounts:      fake.NewClientBuilder().WithScheme(s).WithObjects(account, logical).Build(),
		Policies:      &aggregate{[]ctrlruntimeclient.Client{orgs, other}},
		System:        reach(map[string]ctrlruntimeclient.Client{"orgs": orgs, "other": other}),
		Authorization: reach(map[string]ctrlruntimeclient.Client{"provider": provider}),
	}
	want := []mcreconcile.Request{policyRequest("policies/orgs", "provider"), policyRequest("policies/other", "provider")}
	handler := r.accountInfoEvent("core/c-a", nil)
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[mcreconcile.Request]())
	defer q.ShutDown()
	handler.Create(t.Context(), event.TypedCreateEvent[ctrlruntimeclient.Object]{Object: account}, q)
	require.Equal(t, len(want), q.Len())
	var requests []mcreconcile.Request
	for q.Len() > 0 {
		request, _ := q.Get()
		requests = append(requests, request)
		q.Done(request)
	}
	require.ElementsMatch(t, want, requests)
	handler.Delete(t.Context(), event.TypedDeleteEvent[ctrlruntimeclient.Object]{Object: account}, q)
	require.Equal(t, len(want), q.Len())
	for _, request := range requests {
		for range 3 {
			_, err := r.Reconcile(t.Context(), request)
			require.NoError(t, err)
		}
	}
	for _, c := range []ctrlruntimeclient.Client{orgs, other} {
		var p apiExportPolicy
		require.NoError(t, c.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "provider"}, &p))
		require.Contains(t, p.Finalizers, policyFinalizer)
		require.True(t, meta.IsStatusConditionTrue(p.Status.Conditions, "Reconciled"))
	}
	var roles rbacv1.ClusterRoleList
	require.NoError(t, provider.List(t.Context(), &roles))
	require.Len(t, roles.Items, 2, "one bind role per policy")
}

func TestPolicyRBACEventsRepairDrift(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:*"}, info("a", "root:orgs:a", "c-a"))
	require.NoError(t, f.reconcile())
	ctx := t.Context()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[mcreconcile.Request]())
	defer q.ShutDown()
	handler := policyRBACEvent("assignments/provider", nil)
	reconcileNext := func() {
		t.Helper()
		require.Equal(t, 1, q.Len())
		req, _ := q.Get()
		defer q.Done(req)
		_, err := f.r.Reconcile(ctx, req)
		require.NoError(t, err)
	}

	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, f.provider.List(ctx, &bindings))
	require.Len(t, bindings.Items, 1)
	binding := &bindings.Items[0]
	before := binding.DeepCopy()
	delete(binding.Labels, pmauthorization.PolicyLabel)
	binding.Subjects = nil
	require.NoError(t, f.provider.Update(ctx, binding))
	handler.Update(ctx, event.TypedUpdateEvent[ctrlruntimeclient.Object]{ObjectOld: before, ObjectNew: binding}, q)
	reconcileNext()
	require.NoError(t, f.provider.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding))
	require.Equal(t, "policy", binding.Labels[pmauthorization.PolicyLabel])
	require.Equal(t, []string{"system:cluster:c-a"}, f.subjects())

	require.NoError(t, f.provider.Delete(ctx, binding))
	handler.Delete(ctx, event.TypedDeleteEvent[ctrlruntimeclient.Object]{Object: binding}, q)
	reconcileNext()
	require.Equal(t, []string{"system:cluster:c-a"}, f.subjects())

	role := &rbacv1.ClusterRole{}
	roleKey := ctrlruntimeclient.ObjectKey{Name: policyObjectName(f.policy)}
	require.NoError(t, f.provider.Get(ctx, roleKey, role))
	require.NoError(t, f.provider.Delete(ctx, role))
	handler.Delete(ctx, event.TypedDeleteEvent[ctrlruntimeclient.Object]{Object: role}, q)
	reconcileNext()
	require.NoError(t, f.provider.Get(ctx, roleKey, role))
	require.Len(t, role.Rules, 1)
	require.Equal(t, []string{"bind"}, role.Rules[0].Verbs)
}
