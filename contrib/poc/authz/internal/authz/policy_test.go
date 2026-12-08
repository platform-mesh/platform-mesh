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

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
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
				if !errors.Is(err, ErrUnsupportedCapability) {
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
			got, err := eligibleClusters(infos, tc.expressions)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := eligibleClusters(infos, []string{":root:orgs:a", ":root:orgs:*:x"}); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("an unsupported expression must fail the whole policy, got %v", err)
	}
}

type policyFixture struct {
	t        *testing.T
	scheme   *runtime.Scheme
	source   ctrlruntimeclient.Client
	provider ctrlruntimeclient.Client
	accounts ctrlruntimeclient.Client
	policy   *pmcorev1alpha1.APIExportPolicy //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	r        Reconciler
}

func newPolicyFixture(t *testing.T, expressions []string, infos ...pmcorev1alpha1.AccountInfo) *policyFixture {
	t.Helper()
	s := runtime.NewScheme()
	_ = pmcorev1alpha1.AddToScheme(s)
	_ = rbacv1.AddToScheme(s)
	policy := &pmcorev1alpha1.APIExportPolicy{ObjectMeta: metav1.ObjectMeta{Name: "provider", UID: "policy"}, Spec: pmcorev1alpha1.APIExportPolicySpec{APIExportRef: pmcorev1alpha1.APIExportRef{ClusterPath: "provider", Name: "export"}, AllowPathExpressions: expressions}} //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	f := &policyFixture{t: t, scheme: s, policy: policy}
	f.source = fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(policy).WithObjects(policy).Build()
	f.provider = fake.NewClientBuilder().WithScheme(s).Build()
	f.accounts = fake.NewClientBuilder().WithScheme(s).Build()
	for i := range infos {
		f.addAccount(infos[i])
	}
	f.r = Reconciler{Backend: pmauthorization.BackendKube, Accounts: f.accounts, Workspaces: Workspaces{Authorization: func(name string) (ctrlruntimeclient.Client, error) {
		if name == "provider" {
			return f.provider, nil
		}
		return nil, errors.New("unexpected workspace " + name)
	}}}
	return f
}

func (f *policyFixture) addAccount(i pmcorev1alpha1.AccountInfo) {
	f.t.Helper()
	if err := f.accounts.Create(context.Background(), &i); err != nil {
		f.t.Fatal(err)
	}
}

func (f *policyFixture) removeAccount(name string) {
	f.t.Helper()
	if err := f.accounts.Delete(context.Background(), &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
		f.t.Fatal(err)
	}
}

// reconcile runs the policy to a fixed point, as the poll loop does.
func (f *policyFixture) reconcile() error {
	f.t.Helper()
	var err error
	for range 6 {
		if getErr := f.source.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: f.policy.Name}, f.policy); getErr != nil {
			if ctrlruntimeclient.IgnoreNotFound(getErr) == nil {
				return nil
			}
			f.t.Fatal(getErr)
		}
		err = f.r.Policy(context.Background(), f.source, f.policy)
	}
	return err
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

func TestPolicyProjectsSubtree(t *testing.T) {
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
	if err := f.provider.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "authz-poc-bind-policy"}, &role); err != nil {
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
		if labels[ManagedLabel] != "true" || labels[PolicyLabel] != "policy" {
			t.Fatalf("projected object lacks the managed or policy label: %v", labels)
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

func TestPolicyRejectsUnsupportedExpressionBeforeWriting(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:org-a", ":root:orgs:*:team"}, info("a", "root:orgs:org-a", "c-a"))
	if err := f.reconcile(); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("got %v, want UnsupportedCapability", err)
	}
	if got := f.subjects(); len(got) != 0 {
		t.Fatalf("an unsupported policy projected %v", got)
	}
}

func TestPolicyDeletionRemovesProjection(t *testing.T) {
	f := newPolicyFixture(t, []string{":root:orgs:*"},
		info("a", "root:orgs:org-a", "c-a"),
		info("b", "root:orgs:org-b", "c-b"))
	if err := f.reconcile(); err != nil {
		t.Fatal(err)
	}
	// Another policy's projection must survive.
	other := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "authz-poc-bind-other-0", Labels: map[string]string{PolicyLabel: "other"}}}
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

func TestPolicyExportChangeRemovesPreviousProjection(t *testing.T) {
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
	if err := f.provider.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "authz-poc-bind-policy"}, &role); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(role.Rules[0].ResourceNames, []string{"renamed"}) {
		t.Fatalf("role still names the previous export: %+v", role.Rules)
	}
	if got, want := f.subjects(), []string{"system:cluster:c-a"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
