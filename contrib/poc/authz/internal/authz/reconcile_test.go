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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	language "github.com/openfga/language/pkg/go/transformer"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, rbacv1.AddToScheme(s))
	return s
}

func newGrant(name, user, role string) *pmcorev1alpha1.AuthorizationGrant {
	return &pmcorev1alpha1.AuthorizationGrant{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: k8stypes.UID("uid-" + name), Generation: 1},
		Spec:       pmcorev1alpha1.AuthorizationGrantSpec{Subject: pmcorev1alpha1.GrantSubject{Kind: "User", Name: user}, RoleRef: role},
	}
}

// reconcileUntilStable runs the reconciler like the controller would, re-reading
// the grant between passes, until the grant is gone or n passes have run.
func reconcileUntilStable(t *testing.T, r *Reconciler, c ctrlruntimeclient.Client, cluster, name string, n int) {
	t.Helper()
	for range n {
		var g pmcorev1alpha1.AuthorizationGrant
		err := c.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, &g)
		if apierrors.IsNotFound(err) {
			return
		}
		require.NoError(t, err)
		require.NoError(t, r.Reconcile(t.Context(), c, cluster, &g))
	}
}

func accountInfo() *pmcorev1alpha1.AccountInfo {
	return &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}}
}

func TestReconcileRBACLifecycle(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newGrant("g", "alice", pmcorev1alpha1.AuthorizationGrantRoleMember)
	source := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g, accountInfo()).Build()
	target := fake.NewClientBuilder().WithScheme(s).Build()
	r := &Reconciler{Backend: "rbac", ClientFor: func(name string) (ctrlruntimeclient.Client, error) {
		// The projection target is the grant's own logical cluster.
		require.Equal(t, "account-cluster", name)
		return target, nil
	}}
	reconcileUntilStable(t, r, source, "account-cluster", "g", 3)
	require.NoError(t, source.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
	require.Contains(t, g.Finalizers, Finalizer)
	require.True(t, meta.IsStatusConditionTrue(g.Status.Conditions, "Reconciled"))
	var bindings rbacv1.ClusterRoleBindingList
	require.NoError(t, target.List(ctx, &bindings))
	require.Len(t, bindings.Items, 1)

	// Deleting the grant is the revocation.
	require.NoError(t, source.Delete(ctx, g))
	reconcileUntilStable(t, r, source, "account-cluster", "g", 2)
	require.True(t, apierrors.IsNotFound(source.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)))
	require.NoError(t, target.List(ctx, &bindings))
	require.Empty(t, bindings.Items)
}

func TestReconcileRBACReportsOwnerIsLocal(t *testing.T) {
	ctx := t.Context()
	s := testScheme(t)
	g := newGrant("owner", "alice", pmcorev1alpha1.AuthorizationGrantRoleOwner)
	source := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g, accountInfo()).Build()
	target := fake.NewClientBuilder().WithScheme(s).Build()
	r := &Reconciler{Backend: "rbac", ClientFor: func(string) (ctrlruntimeclient.Client, error) { return target, nil }}
	reconcileUntilStable(t, r, source, "account-cluster", "owner", 3)
	require.NoError(t, source.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "owner"}, g))
	condition := meta.FindStatusCondition(g.Status.Conditions, "Reconciled")
	require.NotNil(t, condition)
	require.Equal(t, metav1.ConditionTrue, condition.Status)
	require.Contains(t, condition.Message, "not inherited")
}

func TestReconcileDeletedWithoutFinalizerIsIgnored(t *testing.T) {
	s := testScheme(t)
	g := newGrant("g", "alice", pmcorev1alpha1.AuthorizationGrantRoleMember)
	g.Finalizers = []string{"other"}
	g.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(g).Build()
	r := &Reconciler{Backend: "rbac", ClientFor: func(string) (ctrlruntimeclient.Client, error) {
		t.Fatal("projected a grant this controller never owned")
		return nil, nil
	}}
	require.NoError(t, r.Reconcile(t.Context(), c, "account-cluster", g))
}

// recordingFGA keeps written tuples in memory.
type recordingFGA struct {
	fga.OpenFGAServiceClient
	tuples map[string]*fga.TupleKey
}

func (m *recordingFGA) Read(_ context.Context, req *fga.ReadRequest, _ ...grpc.CallOption) (*fga.ReadResponse, error) {
	res := &fga.ReadResponse{}
	k := req.TupleKey
	if v, ok := m.tuples[tupleID(k.User, k.Relation, k.Object)]; ok {
		res.Tuples = []*fga.Tuple{{Key: v}}
	}
	return res, nil
}
func (m *recordingFGA) Write(_ context.Context, req *fga.WriteRequest, _ ...grpc.CallOption) (*fga.WriteResponse, error) {
	for _, key := range req.GetWrites().GetTupleKeys() {
		m.tuples[tupleID(key.User, key.Relation, key.Object)] = key
	}
	for _, key := range req.GetDeletes().GetTupleKeys() {
		delete(m.tuples, tupleID(key.User, key.Relation, key.Object))
	}
	return &fga.WriteResponse{}, nil
}

func TestReconcileFGAProjectsParentFromAccountInfo(t *testing.T) {
	for _, test := range []struct {
		name       string
		parent     *pmcorev1alpha1.AccountLocation
		wantParent bool
	}{
		{name: "account", parent: &pmcorev1alpha1.AccountLocation{Name: "org", GeneratedClusterId: "org-cluster"}, wantParent: true},
		{name: "organization"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := testScheme(t)
			g := newGrant("g", "alice", pmcorev1alpha1.AuthorizationGrantRoleOwner)
			info := &pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}, Spec: pmcorev1alpha1.AccountInfoSpec{ParentAccount: test.parent}}
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g, info).Build()
			m := &recordingFGA{tuples: map[string]*fga.TupleKey{}}
			r := &Reconciler{Backend: "openfga", FGA: &FGA{Client: m}}
			reconcileUntilStable(t, r, c, "account-cluster", "g", 3)
			_, hasParent := m.tuples[tupleID(workspaceKey("org-cluster"), "parent", workspaceKey("account-cluster"))]
			require.Equal(t, test.wantParent, hasParent)
			_, hasRole := m.tuples[tupleID("grant:uid-g#assignee", "owner", workspaceKey("account-cluster"))]
			require.True(t, hasRole, "owner relation not written")
		})
	}
}

// A grant outside an account workspace (e.g. in root:orgs) is never projected.
func TestReconcileRequiresAccountWorkspace(t *testing.T) {
	for _, backend := range []string{"rbac", "openfga"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			s := testScheme(t)
			g := newGrant("g", "alice", pmcorev1alpha1.AuthorizationGrantRoleOwner)
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(g).WithObjects(g).Build()
			target := fake.NewClientBuilder().WithScheme(s).Build()
			m := &recordingFGA{tuples: map[string]*fga.TupleKey{}}
			r := &Reconciler{Backend: backend, FGA: &FGA{Client: m}, ClientFor: func(string) (ctrlruntimeclient.Client, error) { return target, nil }}
			require.NoError(t, r.Reconcile(ctx, c, "orgs-cluster", g)) // finalizer
			require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
			require.Error(t, r.Reconcile(ctx, c, "orgs-cluster", g))
			require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g))
			require.Equal(t, "AccountInfoPending", meta.FindStatusCondition(g.Status.Conditions, "Reconciled").Reason)
			require.Empty(t, m.tuples)
			var bindings rbacv1.ClusterRoleBindingList
			require.NoError(t, target.List(ctx, &bindings))
			require.Empty(t, bindings.Items)

			// Deleting such a grant releases it without a backend write.
			require.NoError(t, c.Delete(ctx, g))
			reconcileUntilStable(t, r, c, "orgs-cluster", "g", 2)
			require.True(t, apierrors.IsNotFound(c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "g"}, g)))
		})
	}
}

func TestRequiredRole(t *testing.T) {
	for _, test := range []struct {
		attrs authorizationv1.ResourceAttributes
		want  string
	}{
		{authorizationv1.ResourceAttributes{Group: "core.platform-mesh.io", Resource: "accountinfos", Verb: "get"}, "member"},
		{authorizationv1.ResourceAttributes{Group: "core.platform-mesh.io", Resource: "authorizationgrants", Verb: "list"}, "member"},
		{authorizationv1.ResourceAttributes{Group: "core.platform-mesh.io", Resource: "accounts", Verb: "get_iam_users"}, "member"},
		{authorizationv1.ResourceAttributes{Group: "orchestrate.platform-mesh.io", Resource: "httpbins", Verb: "create"}, "owner"},
		{authorizationv1.ResourceAttributes{Group: "core.platform-mesh.io", Resource: "accounts", Verb: "create"}, "owner"},
		{authorizationv1.ResourceAttributes{Group: "core.platform-mesh.io", Resource: "authorizationgrants", Verb: "delete"}, "owner"},
		{authorizationv1.ResourceAttributes{Group: "core.platform-mesh.io", Resource: "accounts", Verb: "manage_iam_roles"}, "owner"},
	} {
		got, ok := RequiredRole(&test.attrs)
		require.True(t, ok, "%+v", test.attrs)
		require.Equal(t, test.want, got, "%+v", test.attrs)
	}
}

type failingFGA struct{ fga.OpenFGAServiceClient }

func (failingFGA) Check(context.Context, *fga.CheckRequest, ...grpc.CallOption) (*fga.CheckResponse, error) {
	return nil, fmt.Errorf("offline")
}
func TestWebhookFailsClosed(t *testing.T) {
	b := &FGA{Client: failingFGA{}}
	req := httptest.NewRequest(http.MethodPost, "/authz", strings.NewReader(`{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","spec":{"user":"alice","extra":{"authorization.kcp.io/cluster-name":["target"]},"resourceAttributes":{"group":"orchestrate.platform-mesh.io","resource":"httpbins","verb":"get"}}}`))
	out := httptest.NewRecorder()
	b.Handler().ServeHTTP(out, req)
	var review authorizationv1.SubjectAccessReview
	if err := json.Unmarshal(out.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	if review.Status.Allowed || !review.Status.Denied {
		t.Fatal("backend error did not deny managed request")
	}
}
func TestModelAndIdentityEncoding(t *testing.T) {
	if _, err := language.TransformDSLToProto(Model); err != nil {
		t.Fatal(err)
	}
	if userKey("a:b") == userKey("a.b") {
		t.Fatal("identity collision")
	}
	for _, a := range []authorizationv1.ResourceAttributes{{Group: "rbac.authorization.k8s.io", Resource: "clusterrolebindings", Verb: "create"}, {Resource: "secrets", Verb: "get"}, {Group: "core.platform-mesh.io", Resource: "accountinfos", Verb: "update"}, {Group: "orchestrate.platform-mesh.io", Resource: "httpbins", Subresource: "status", Verb: "update"}} {
		if _, ok := RequiredRole(&a); ok {
			t.Fatalf("unexpected management authority: %#v", a)
		}
	}
}

type policyListErrorClient struct {
	ctrlruntimeclient.Client
	listErr error
}

func (c policyListErrorClient) List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
	if _, ok := list.(*pmcorev1alpha1.APIExportPolicyList); ok {
		return c.listErr
	}
	return c.Client.List(ctx, list, opts...)
}
func TestOptionalPolicyAPIMayBeAbsent(t *testing.T) {
	for _, test := range []struct {
		name    string
		err     error
		wantErr bool
	}{
		{"API not installed", &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: pmcorev1alpha1.GroupName, Kind: "APIExportPolicy"}}, false},
		{"API failure", fmt.Errorf("API unavailable"), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := runtime.NewScheme()
			_ = pmcorev1alpha1.AddToScheme(s)
			c := policyListErrorClient{Client: fake.NewClientBuilder().WithScheme(s).Build(), listErr: test.err}
			r := Reconciler{ClientFor: func(string) (ctrlruntimeclient.Client, error) { return c, nil }}
			if err := r.Policies(context.Background(), "account-workspace"); (err != nil) != test.wantErr {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
