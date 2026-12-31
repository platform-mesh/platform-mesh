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

package migrations

import (
	"context"
	"errors"
	"testing"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	testOrgRole       = "role:core_platform-mesh_io_account/orgs-cluster/acme/"
	testOrg           = "core_platform-mesh_io_account:orgs-cluster/acme"
	testNamespaceRole = "role:core_namespace/acme-cluster/"
)

// fakeStore answers Read from a list of tuples, one tuple per page.
type fakeStore struct {
	openfgav1.OpenFGAServiceClient
	tuples []*openfgav1.TupleKey
	// written is when a tuple was written, by user. The others are of the
	// creation of the account.
	written map[string]time.Time
	changes []*openfgav1.TupleChange
	err     error
	reads   int
}

var accountCreated = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// ReadChanges returns one change per page, and a token with the last one too.
func (f *fakeStore) ReadChanges(_ context.Context, req *openfgav1.ReadChangesRequest, _ ...grpc.CallOption) (*openfgav1.ReadChangesResponse, error) {
	if req.GetStoreId() != "store-id" || req.GetType() != "role" {
		return nil, errors.New("unexpected request")
	}
	var matches []*openfgav1.TupleChange
	for _, change := range f.changes {
		if !change.GetTimestamp().AsTime().Before(req.GetStartTime().AsTime()) {
			matches = append(matches, change)
		}
	}
	page := len(req.GetContinuationToken())
	if page >= len(matches) {
		return &openfgav1.ReadChangesResponse{ContinuationToken: req.GetContinuationToken()}, nil
	}
	return &openfgav1.ReadChangesResponse{Changes: matches[page : page+1], ContinuationToken: req.GetContinuationToken() + "x"}, nil
}

func (f *fakeStore) Read(_ context.Context, req *openfgav1.ReadRequest, _ ...grpc.CallOption) (*openfgav1.ReadResponse, error) {
	f.reads++
	if f.err != nil {
		return nil, f.err
	}
	if req.GetStoreId() != "store-id" {
		return nil, errors.New("store not found")
	}
	key := req.GetTupleKey()
	var matches []*openfgav1.Tuple
	for _, tuple := range f.tuples {
		if tuple.GetObject() == key.GetObject() && tuple.GetRelation() == key.GetRelation() && (key.GetUser() == "" || key.GetUser() == tuple.GetUser()) {
			written, ok := f.written[tuple.GetUser()]
			if !ok {
				written = accountCreated
			}
			matches = append(matches, &openfgav1.Tuple{Key: tuple, Timestamp: timestamppb.New(written)})
		}
	}
	page := len(req.GetContinuationToken())
	if page >= len(matches) {
		return &openfgav1.ReadResponse{}, nil
	}
	response := &openfgav1.ReadResponse{Tuples: matches[page : page+1]}
	if page+1 < len(matches) {
		response.ContinuationToken = req.GetContinuationToken() + "x"
	}
	return response, nil
}

func tuple(user, relation, object string) *openfgav1.TupleKey {
	return &openfgav1.TupleKey{User: user, Relation: relation, Object: object}
}

func rolesClient(objs ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	scheme := keycloakMigrationScheme()
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(pmopenfgav1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&pmopenfgav1alpha1.Store{}).WithObjects(objs...).Build()
}

type rolesFixture struct {
	orgs, org ctrlruntimeclient.Client
	store     *fakeStore
	deps      Deps
}

// newRolesFixture is one organization, acme, as an earlier release leaves it:
// alice created it, and is owner through the tuples of its Store.
func newRolesFixture(tuples ...*openfgav1.TupleKey) rolesFixture {
	creator := "alice@example.com"
	storeTuples := []pmopenfgav1alpha1.Tuple{
		{User: "user:" + creator, Relation: "assignee", Object: testOrgRole + "owner"},
		{User: testOrgRole + "owner#assignee", Relation: "owner", Object: testOrg},
		{User: "user:*", Relation: "authenticated", Object: "role:authenticated"},
	}
	f := rolesFixture{
		store: &fakeStore{tuples: tuples},
		orgs: rolesClient(readyWorkspace("acme"),
			&pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "acme"}, Spec: pmcorev1alpha1.AccountSpec{Creator: &creator}},
			&pmopenfgav1alpha1.Store{
				ObjectMeta: metav1.ObjectMeta{Name: "acme"},
				Spec:       pmopenfgav1alpha1.StoreSpec{Tuples: storeTuples},
				Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "store-id", ManagedTuples: storeTuples},
			}),
		org: rolesClient(
			&pmcorev1alpha1.AccountInfo{ObjectMeta: metav1.ObjectMeta{Name: "account"}, Spec: pmcorev1alpha1.AccountInfoSpec{
				Account: pmcorev1alpha1.AccountLocation{Name: "acme", OriginClusterId: "orgs-cluster", GeneratedClusterId: "acme-cluster"},
			}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}}),
	}
	helper := new(mocks.KcpHelper)
	helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).Return(f.orgs, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, orgsPath+":acme").Return(f.org, nil)
	f.deps = Deps{KcpHelper: helper, Config: &rest.Config{}, OpenFGA: f.store}
	return f
}

func (f rolesFixture) run(t *testing.T) error {
	t.Helper()
	return bindAuthorizationTree(t.Context(), f.deps, orgsPath, true, true, nil)
}

// roles returns the assignments as "<namespace>/<role>/<user>".
func (f rolesFixture) roles(t *testing.T) []string {
	t.Helper()
	var account rbacv1.ClusterRoleBindingList
	require.NoError(t, f.org.List(t.Context(), &account))
	var namespaced rbacv1.RoleBindingList
	require.NoError(t, f.org.List(t.Context(), &namespaced))
	got := make([]string, 0, len(account.Items)+len(namespaced.Items))
	for i := range account.Items {
		role, ok := pmauthorization.RoleOf(&account.Items[i])
		require.True(t, ok)
		got = append(got, "/"+role+"/"+account.Items[i].Subjects[0].Name)
	}
	for i := range namespaced.Items {
		role, ok := pmauthorization.NamespaceRoleOf(&namespaced.Items[i])
		require.True(t, ok)
		got = append(got, namespaced.Items[i].Namespace+"/"+role+"/"+namespaced.Items[i].Subjects[0].Name)
	}
	return got
}

func (f rolesFixture) bound(t *testing.T) bool {
	t.Helper()
	bound, err := hasAuthorizationBinding(t.Context(), f.org)
	require.NoError(t, err)
	return bound
}

func (f rolesFixture) creatorPublished(t *testing.T) bool {
	t.Helper()
	var account pmcorev1alpha1.Account
	require.NoError(t, f.orgs.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "acme"}, &account))
	return account.Annotations[pmauthorization.CreatorPublishedAnnotation] == "true"
}

func TestImportRoles(t *testing.T) {
	t.Parallel()
	conditional := tuple("user:temp@example.com", "assignee", testOrgRole+"member")
	conditional.Condition = &openfgav1.RelationshipCondition{Name: "until"}
	f := newRolesFixture(
		tuple("user:alice@example.com", "assignee", testOrgRole+"owner"),
		tuple("user:bob@example.com", "assignee", testOrgRole+"owner"),
		tuple(testOrgRole+"owner#assignee", "owner", testOrg),
		tuple("user:carol@example.com", "assignee", testOrgRole+"member"),
		tuple(testOrgRole+"member#assignee", "member", testOrg),
		// Not expressible as a role binding of a user.
		tuple("user:*", "assignee", testOrgRole+"member"),
		conditional,
		tuple("user:dave@example.com", "assignee", testNamespaceRole+"team/member"),
		tuple(testNamespaceRole+"team/member#assignee", "member", "core_namespace:acme-cluster/team"),
		// Assigned, but the role gives no access to the namespace.
		tuple("user:erin@example.com", "assignee", testNamespaceRole+"team/owner"),
		// The namespace does not exist anymore.
		tuple("user:frank@example.com", "assignee", testNamespaceRole+"gone/member"),
		tuple(testNamespaceRole+"gone/member#assignee", "member", "core_namespace:acme-cluster/gone"),
	)
	want := []string{"/owner/alice@example.com", "/owner/bob@example.com", "/member/carol@example.com", "team/member/dave@example.com"}

	require.NoError(t, f.run(t))
	require.ElementsMatch(t, want, f.roles(t))
	require.True(t, f.bound(t))
	require.True(t, f.creatorPublished(t))

	var info pmcorev1alpha1.AccountInfo
	require.NoError(t, f.org.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "account"}, &info))
	require.Equal(t, "store-id", info.Spec.FGA.Store.Id)

	var store pmopenfgav1alpha1.Store
	require.NoError(t, f.orgs.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "acme"}, &store))
	for _, tuples := range [][]pmopenfgav1alpha1.Tuple{store.Spec.Tuples, store.Status.ManagedTuples} {
		require.Len(t, tuples, 1)
		require.Equal(t, "role:authenticated", tuples[0].Object)
	}

	// From here on the role bindings count: a role revoked there stays
	// revoked, although OpenFGA still has it until the next sync.
	reads := f.store.reads
	require.NoError(t, f.org.DeleteAllOf(t.Context(), &rbacv1.ClusterRoleBinding{}))
	require.NoError(t, f.run(t))
	require.Equal(t, []string{"team/member/dave@example.com"}, f.roles(t))
	require.Equal(t, reads, f.store.reads)
}

func TestImportRolesRevokedCreator(t *testing.T) {
	t.Parallel()
	f := newRolesFixture(
		tuple("user:bob@example.com", "assignee", testOrgRole+"owner"),
		tuple(testOrgRole+"owner#assignee", "owner", testOrg),
	)
	require.NoError(t, f.run(t))
	require.Equal(t, []string{"/owner/bob@example.com"}, f.roles(t))
	require.True(t, f.creatorPublished(t), "the account-operator would make the creator an owner again")
}

// The pm-openfga-operator of earlier releases made a creator owner again on
// every reconcile, also after the role was revoked.
func TestImportRolesCreatorAssignedAgain(t *testing.T) {
	t.Parallel()
	const alice, bob = "user:alice@example.com", "user:bob@example.com"
	change := func(after time.Duration, operation openfgav1.TupleOperation, user, role string) *openfgav1.TupleChange {
		return &openfgav1.TupleChange{
			TupleKey:  tuple(user, "assignee", testOrgRole+role),
			Operation: operation,
			Timestamp: timestamppb.New(accountCreated.Add(after)),
		}
	}
	const (
		write  = openfgav1.TupleOperation_TUPLE_OPERATION_WRITE
		remove = openfgav1.TupleOperation_TUPLE_OPERATION_DELETE
	)
	for name, tc := range map[string]struct {
		owners  []string
		written time.Duration
		changes []*openfgav1.TupleChange
		want    []string
	}{
		"revoked and assigned again": {
			owners:  []string{alice, bob},
			written: time.Hour,
			changes: []*openfgav1.TupleChange{
				change(0, write, alice, "owner"),
				change(time.Minute, write, bob, "owner"),
				change(2*time.Minute, remove, alice, "owner"),
				change(time.Hour, write, alice, "owner"),
			},
			want: []string{"/owner/bob@example.com"},
		},
		"the only owner of an organization stays": {
			owners:  []string{alice},
			written: time.Hour,
			changes: []*openfgav1.TupleChange{change(time.Minute, remove, alice, "owner"), change(time.Hour, write, alice, "owner")},
			want:    []string{"/owner/alice@example.com"},
		},
		"never revoked": {
			owners:  []string{alice, bob},
			written: time.Hour,
			changes: []*openfgav1.TupleChange{
				change(time.Minute, remove, alice, "member"),
				change(time.Minute, remove, bob, "owner"),
				change(time.Hour, write, alice, "owner"),
			},
			want: []string{"/owner/alice@example.com", "/owner/bob@example.com"},
		},
		"revoked in a deleted account of the same name": {
			owners:  []string{alice, bob},
			written: time.Second,
			changes: []*openfgav1.TupleChange{change(-time.Hour, remove, alice, "owner"), change(time.Second, write, alice, "owner")},
			want:    []string{"/owner/alice@example.com", "/owner/bob@example.com"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tuples := []*openfgav1.TupleKey{tuple(testOrgRole+"owner#assignee", "owner", testOrg)}
			for _, owner := range tc.owners {
				tuples = append(tuples, tuple(owner, "assignee", testOrgRole+"owner"))
			}
			f := newRolesFixture(tuples...)
			f.store.written = map[string]time.Time{alice: accountCreated.Add(tc.written)}
			f.store.changes = tc.changes
			require.NoError(t, f.run(t))
			require.ElementsMatch(t, tc.want, f.roles(t))
			require.True(t, f.creatorPublished(t))
		})
	}
}

// The owners of the parent own an account as well, so it can lose its last own
// owner.
func TestWithoutRevokedCreatorOfAccount(t *testing.T) {
	t.Parallel()
	const role = "role:core_platform-mesh_io_account/acme-cluster/team/owner"
	alice := tuple("user:alice@example.com", "assignee", role)
	importer := roleImporter{store: "store-id", path: orgsPath + ":acme:team", creator: "alice@example.com", fga: &fakeStore{
		tuples:  []*openfgav1.TupleKey{alice, tuple(role+"#assignee", "owner", "core_platform-mesh_io_account:acme-cluster/team")},
		written: map[string]time.Time{alice.GetUser(): accountCreated.Add(time.Hour)},
		changes: []*openfgav1.TupleChange{{
			TupleKey:  alice,
			Operation: openfgav1.TupleOperation_TUPLE_OPERATION_DELETE,
			Timestamp: timestamppb.New(accountCreated.Add(time.Minute)),
		}},
	}}
	owners, err := importer.withoutRevokedCreator(t.Context(), []string{"alice@example.com"}, "acme-cluster/team")
	require.NoError(t, err)
	require.Empty(t, owners)
}

// A workspace that is not imported must not get the binding: the
// authorization-controller would remove its roles from OpenFGA.
func TestImportRolesFailureLeavesWorkspaceUnbound(t *testing.T) {
	t.Parallel()
	f := newRolesFixture(
		tuple("user:bob@example.com", "assignee", testOrgRole+"owner"),
		tuple(testOrgRole+"owner#assignee", "owner", testOrg),
	)
	f.store.err = errors.New("connection refused")
	require.ErrorContains(t, f.run(t), "importing the roles of root:orgs:acme")
	require.False(t, f.bound(t))
	require.False(t, f.creatorPublished(t))

	f.store.err = nil
	require.NoError(t, f.run(t))
	require.Equal(t, []string{"/owner/bob@example.com"}, f.roles(t))
	require.True(t, f.bound(t))
}

// An interrupted import continues without assigning a user twice.
func TestImportRolesContinues(t *testing.T) {
	t.Parallel()
	f := newRolesFixture(
		tuple("user:alice@example.com", "assignee", testOrgRole+"owner"),
		tuple("user:bob@example.com", "assignee", testOrgRole+"owner"),
		tuple(testOrgRole+"owner#assignee", "owner", testOrg),
	)
	require.NoError(t, f.org.Create(t.Context(), pmauthorization.NewBinding("creator", pmauthorization.Owner, "alice@example.com")))
	require.NoError(t, f.run(t))
	require.ElementsMatch(t, []string{"/owner/alice@example.com", "/owner/bob@example.com"}, f.roles(t))
}

// A workspace created by the earlier release may finish without the binding
// after the run that saw it initializing.
func TestImportRolesRechecksInitializingWorkspaces(t *testing.T) {
	t.Parallel()
	f := newRolesFixture(
		tuple("user:bob@example.com", "assignee", testOrgRole+"owner"),
		tuple(testOrgRole+"owner#assignee", "owner", testOrg),
	)
	setPhase := func(phase kcpcorev1alpha1.LogicalClusterPhaseType) {
		var workspace kcptenancyv1alpha1.Workspace
		require.NoError(t, f.orgs.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "acme"}, &workspace))
		workspace.Status.Phase = phase
		require.NoError(t, f.orgs.Update(t.Context(), &workspace))
	}
	rechecks := 0
	f.deps.Recheck = func() { rechecks++ }

	setPhase(kcpcorev1alpha1.LogicalClusterPhaseInitializing)
	require.NoError(t, f.run(t))
	require.Equal(t, 1, rechecks)
	require.False(t, f.bound(t))

	setPhase(kcpcorev1alpha1.LogicalClusterPhaseReady)
	require.NoError(t, f.run(t))
	require.Equal(t, 1, rechecks)
	require.True(t, f.bound(t))
	require.Equal(t, []string{"/owner/bob@example.com"}, f.roles(t))
}
