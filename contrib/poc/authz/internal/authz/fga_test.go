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
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type uncertainWrites struct {
	fga.OpenFGAServiceClient
	tuples           map[string]*fga.TupleKey
	loseNextResponse bool
}

func tupleID(user, relation, object string) string { return user + "|" + relation + "|" + object }
func (m *uncertainWrites) Read(_ context.Context, req *fga.ReadRequest, _ ...grpc.CallOption) (*fga.ReadResponse, error) {
	res := &fga.ReadResponse{}
	k := req.TupleKey
	if v, ok := m.tuples[tupleID(k.User, k.Relation, k.Object)]; ok {
		res.Tuples = []*fga.Tuple{{Key: v}}
	}
	return res, nil
}
func (m *uncertainWrites) Write(_ context.Context, req *fga.WriteRequest, _ ...grpc.CallOption) (*fga.WriteResponse, error) {
	for _, key := range req.GetWrites().GetTupleKeys() {
		id := tupleID(key.User, key.Relation, key.Object)
		if _, exists := m.tuples[id]; exists {
			return nil, fmt.Errorf("duplicate write")
		}
		m.tuples[id] = key
	}
	for _, key := range req.GetDeletes().GetTupleKeys() {
		delete(m.tuples, tupleID(key.User, key.Relation, key.Object))
	}
	if m.loseNextResponse {
		m.loseNextResponse = false
		return nil, fmt.Errorf("response lost after commit")
	}
	return &fga.WriteResponse{}, nil
}
func TestFGARetryAfterUnknownWriteOutcome(t *testing.T) {
	m := &uncertainWrites{tuples: map[string]*fga.TupleKey{}, loseNextResponse: true}
	b := FGA{Client: m}
	g := &pmcorev1alpha1.AuthorizationGrant{ObjectMeta: metav1.ObjectMeta{UID: "grant"}, Spec: pmcorev1alpha1.AuthorizationGrantSpec{Subject: pmcorev1alpha1.GrantSubject{Kind: "User", Name: "alice"}, RoleRef: pmcorev1alpha1.AuthorizationGrantRoleMember}}
	ctx := context.Background()
	if err := b.Apply(ctx, g, "target"); err == nil {
		t.Fatal("did not surface unknown write outcome")
	}
	if err := b.Apply(ctx, g, "target"); err != nil {
		t.Fatal(err)
	}
	if len(m.tuples) != 2 {
		t.Fatal("retry failed to converge")
	}
	g.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	m.loseNextResponse = true
	if err := b.Apply(ctx, g, "target"); err == nil {
		t.Fatal("did not surface unknown delete outcome")
	}
	if err := b.Apply(ctx, g, "target"); err != nil {
		t.Fatal(err)
	}
	if len(m.tuples) != 0 {
		t.Fatal("revocation left permissions behind")
	}
}

func TestFGATuplesUseMainFormat(t *testing.T) {
	a := Account{StoreID: "store", Origin: "org-cluster", Name: "team-a"}
	for _, test := range []struct {
		name, objectType, role string
		assignment, link       *fga.TupleKey
	}{
		{
			name: "owner", role: "owner",
			assignment: &fga.TupleKey{User: "user:alice@example.com", Relation: "assignee", Object: "role:core_platform-mesh_io_account/org-cluster/team-a/owner"},
			link:       &fga.TupleKey{User: "role:core_platform-mesh_io_account/org-cluster/team-a/owner#assignee", Relation: "owner", Object: "core_platform-mesh_io_account:org-cluster/team-a"},
		},
		{
			name: "member with a configured object type", objectType: "account", role: "member",
			assignment: &fga.TupleKey{User: "user:alice@example.com", Relation: "assignee", Object: "role:account/org-cluster/team-a/member"},
			link:       &fga.TupleKey{User: "role:account/org-cluster/team-a/member#assignee", Relation: "member", Object: "account:org-cluster/team-a"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assignment, link := (&FGA{ObjectType: test.objectType}).Tuples(a, "alice@example.com", test.role)
			require.Equal(t, test.assignment, assignment)
			require.Equal(t, test.link, link)
		})
	}
}

func TestAccountFromInfo(t *testing.T) {
	info := func(store, origin, name string) *pmcorev1alpha1.AccountInfo {
		return &pmcorev1alpha1.AccountInfo{Spec: pmcorev1alpha1.AccountInfoSpec{
			FGA:     pmcorev1alpha1.FGAInfo{Store: pmcorev1alpha1.StoreInfo{Id: store}},
			Account: pmcorev1alpha1.AccountLocation{Name: name, OriginClusterId: origin},
		}}
	}
	a, err := AccountFromInfo(info("store", "org-cluster", "team-a"))
	require.NoError(t, err)
	require.Equal(t, Account{StoreID: "store", Origin: "org-cluster", Name: "team-a"}, a)

	_, err = AccountFromInfo(info("", "org-cluster", "team-a"))
	require.ErrorIs(t, err, ErrStorePending)
	_, err = AccountFromInfo(info("store", "", "team-a"))
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrStorePending)
}

// recordingOrgStore keeps the tuples of every store in memory and the requests it
// received.
type recordingOrgStore struct {
	fga.OpenFGAServiceClient
	tuples   map[string]bool
	requests []*fga.WriteRequest
}

func newRecordingOrgStore() *recordingOrgStore { return &recordingOrgStore{tuples: map[string]bool{}} }

func storeTupleID(store string, k *fga.TupleKey) string {
	return store + "|" + k.User + "|" + k.Relation + "|" + k.Object
}

func (m *recordingOrgStore) Write(_ context.Context, req *fga.WriteRequest, _ ...grpc.CallOption) (*fga.WriteResponse, error) {
	m.requests = append(m.requests, req)
	for _, k := range req.GetWrites().GetTupleKeys() {
		m.tuples[storeTupleID(req.StoreId, k)] = true
	}
	for _, k := range req.GetDeletes().GetTupleKeys() {
		delete(m.tuples, storeTupleID(req.StoreId, &fga.TupleKey{User: k.User, Relation: k.Relation, Object: k.Object}))
	}
	return &fga.WriteResponse{}, nil
}

func (m *recordingOrgStore) has(store, user, relation, object string) bool {
	return m.tuples[storeTupleID(store, &fga.TupleKey{User: user, Relation: relation, Object: object})]
}

func newRoleAssignment(name, user, role string) *pmauthorizationv1alpha1.RoleAssignment {
	return &pmauthorizationv1alpha1.RoleAssignment{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: k8stypes.UID("uid-" + name), Generation: 1},
		Spec:       pmauthorizationv1alpha1.RoleAssignmentSpec{Subject: pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: user}, RoleRef: role},
	}
}

func TestFGAApplyIsIdempotentAndKeepsTheRoleLink(t *testing.T) {
	ctx := t.Context()
	a := Account{StoreID: "store", Origin: "org-cluster", Name: "team-a"}
	m := newRecordingOrgStore()
	b := &FGA{Client: m}
	g := newRoleAssignment("g", "alice@example.com", pmauthorizationv1alpha1.RoleAssignmentRoleMember)
	assignment, link := b.Tuples(a, "alice@example.com", "member")
	scheme := runtime.NewScheme()
	require.NoError(t, pmauthorizationv1alpha1.AddToScheme(scheme))
	duplicate := newRoleAssignment("duplicate", g.Spec.Subject.Name, "member")
	bob := newRoleAssignment("bob", "bob@example.com", "member")
	for _, other := range []*pmauthorizationv1alpha1.RoleAssignment{duplicate, bob} {
		other.Finalizers = []string{pmauthorizationv1alpha1.RoleAssignmentFinalizer}
	}
	pending := newRoleAssignment("pending", g.Spec.Subject.Name, "member")
	workspace := fake.NewClientBuilder().WithScheme(scheme).WithObjects(g, duplicate, bob, pending).Build()

	require.NoError(t, b.ApplyRoleAssignment(ctx, a, g, workspace))
	require.Len(t, m.requests, 1)
	require.Equal(t, "store", m.requests[0].StoreId)
	require.Equal(t, "ignore", m.requests[0].Writes.OnDuplicate, "tuples iam-service or the operator wrote must not fail the write")
	require.True(t, m.has("store", assignment.User, assignment.Relation, assignment.Object))
	require.True(t, m.has("store", link.User, link.Relation, link.Object))

	g.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	require.NoError(t, b.ApplyRoleAssignment(ctx, a, g, workspace), "shared")
	require.Len(t, m.requests, 1, "a shared assignment is not touched")

	require.NoError(t, workspace.Delete(ctx, duplicate))
	require.NoError(t, b.ApplyRoleAssignment(ctx, a, g, workspace))
	require.Equal(t, "ignore", m.requests[1].Deletes.OnMissing)
	require.False(t, m.has("store", assignment.User, assignment.Relation, assignment.Object))
	require.True(t, m.has("store", link.User, link.Relation, link.Object), "the role link is shared by every assignee")

	require.NoError(t, workspace.Delete(ctx, bob))
	require.NoError(t, b.ApplyRoleAssignment(ctx, a, g, workspace))
	require.False(t, m.has("store", link.User, link.Relation, link.Object), "the last assignment releases the role link")
}

func TestFGAApplyRejectsInvalidIntent(t *testing.T) {
	m := newRecordingOrgStore()
	g := newRoleAssignment("g", "alice@example.com", "admin")
	require.Error(t, (&FGA{Client: m}).ApplyRoleAssignment(t.Context(), Account{StoreID: "store"}, g, nil))
	require.Empty(t, m.requests)
}
