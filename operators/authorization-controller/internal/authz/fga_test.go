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
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
)

func TestFGATuplesUseMainFormat(t *testing.T) {
	a := fgaAccount{StoreID: "store", Origin: "org-cluster", Name: "team-a"}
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
			assignment, link := NewFGA(nil, test.objectType).(*openFGA).tuples(a, "alice@example.com", test.role)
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
	a, err := accountFromInfo(info("store", "org-cluster", "team-a"))
	require.NoError(t, err)
	require.Equal(t, fgaAccount{StoreID: "store", Origin: "org-cluster", Name: "team-a"}, a)

	_, err = accountFromInfo(info("", "org-cluster", "team-a"))
	require.ErrorIs(t, err, errStorePending)
	_, err = accountFromInfo(info("store", "", "team-a"))
	require.Error(t, err)
	require.NotErrorIs(t, err, errStorePending)
}

// recordingOrgStore keeps the tuples of every store in memory and the requests it
// received.
type recordingOrgStore struct {
	scans int
	fga.OpenFGAServiceClient
	tuples   map[string]*fga.TupleKey
	requests []*fga.WriteRequest
}

func newRecordingOrgStore() *recordingOrgStore {
	return &recordingOrgStore{tuples: map[string]*fga.TupleKey{}}
}

func storeTupleID(store string, k *fga.TupleKey) string {
	return store + "|" + k.User + "|" + k.Relation + "|" + k.Object
}

func (m *recordingOrgStore) Write(_ context.Context, req *fga.WriteRequest, _ ...grpc.CallOption) (*fga.WriteResponse, error) {
	for _, k := range req.GetWrites().GetTupleKeys() {
		if err := k.Validate(); err != nil {
			return nil, err
		}
	}
	m.requests = append(m.requests, req)
	for _, k := range req.GetWrites().GetTupleKeys() {
		m.tuples[storeTupleID(req.StoreId, k)] = k
	}
	for _, k := range req.GetDeletes().GetTupleKeys() {
		delete(m.tuples, storeTupleID(req.StoreId, &fga.TupleKey{User: k.User, Relation: k.Relation, Object: k.Object}))
	}
	return &fga.WriteResponse{}, nil
}

func (m *recordingOrgStore) has(store, user, relation, object string) bool {
	return m.tuples[storeTupleID(store, &fga.TupleKey{User: user, Relation: relation, Object: object})] != nil
}

// Read returns one tuple per page to exercise pagination.
func (m *recordingOrgStore) Read(_ context.Context, req *fga.ReadRequest, _ ...grpc.CallOption) (*fga.ReadResponse, error) {
	filter := req.GetTupleKey()
	if filter == nil && req.ContinuationToken == "" {
		m.scans++
	}
	var result []*fga.Tuple
	for _, id := range slices.Sorted(maps.Keys(m.tuples)) {
		tuple := m.tuples[id]
		if strings.HasPrefix(id, req.StoreId+"|") && (filter == nil || (tuple.Relation == filter.Relation && tuple.Object == filter.Object && (filter.User == "" || tuple.User == filter.User))) {
			result = append(result, &fga.Tuple{Key: tuple})
		}
	}
	offset, _ := strconv.Atoi(req.ContinuationToken)
	if offset >= len(result) {
		return &fga.ReadResponse{}, nil
	}
	response := &fga.ReadResponse{Tuples: result[offset : offset+1]}
	if offset+1 < len(result) {
		response.ContinuationToken = strconv.Itoa(offset + 1)
	}
	return response, nil
}

const memberRole = "role:core_platform-mesh_io_account/org-cluster/team-a/member"

func TestFGASyncBindingChanges(t *testing.T) {
	a := fgaAccount{StoreID: "store", Origin: "org-cluster", Name: "team-a"}
	store := newRecordingOrgStore()
	backend := NewFGA(store, "").(*openFGA)
	info := fgaAccountInfo(a.StoreID)
	alice := pmauthorization.NewBinding("alice", member, "alice")
	multi := pmauthorization.NewBinding("multi", member, "alice")
	multi.Subjects = append(multi.Subjects,
		rbacv1.Subject{Kind: rbacv1.UserKind, Name: "bob"},
		rbacv1.Subject{Kind: rbacv1.GroupKind, Name: "team"},
		rbacv1.Subject{Kind: rbacv1.UserKind, Name: "*"},
		rbacv1.Subject{Kind: rbacv1.UserKind, Name: "team#member"},
	)
	unsupportedOwner := pmauthorization.NewBinding("unsupported", owner, strings.Repeat("x", 512))
	inherited := pmauthorization.NewBinding("inherited", member, "ignored")
	inherited.Labels[pmauthorization.InheritedLabel] = "true"
	foreign := &fga.TupleKey{User: "team:external#member", Relation: "assignee", Object: memberRole}
	_, link := backend.tuples(a, "", member)
	for _, step := range []struct {
		name       string
		bindings   []rbacv1.ClusterRoleBinding
		addForeign bool
		assignees  []string
		linked     bool
	}{
		{name: "multi-subject and overlap", bindings: []rbacv1.ClusterRoleBinding{*alice, *multi, *inherited}, assignees: []string{"user:alice", "user:bob"}, linked: true},
		{name: "revoke one member with an unsupported owner subject", bindings: []rbacv1.ClusterRoleBinding{*alice, *unsupportedOwner}, assignees: []string{"user:alice"}, linked: true},
		{name: "preserve foreign assignee and link", addForeign: true, assignees: []string{foreign.User}, linked: true},
		{name: "remove empty role link"},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.addForeign {
				store.tuples[storeTupleID(a.StoreID, foreign)] = foreign
			} else {
				delete(store.tuples, storeTupleID(a.StoreID, foreign))
			}
			require.NoError(t, backend.Sync(t.Context(), info, step.bindings, nil))
			require.Equal(t, step.linked, store.has(a.StoreID, link.User, link.Relation, link.Object))
			for _, user := range step.assignees {
				require.True(t, store.has(a.StoreID, user, "assignee", memberRole), user)
			}
			expected := len(step.assignees)
			if step.linked {
				expected++
			}
			require.Len(t, store.tuples, expected)
			writes := len(store.requests)
			require.NoError(t, backend.Sync(t.Context(), info, step.bindings, nil))
			require.Len(t, store.requests, writes)
		})
	}
}

func TestFGASyncNamespacesRevokesMissingBindingsAfterRestart(t *testing.T) {
	store := newRecordingOrgStore()
	info := fgaAccountInfo("store")
	cluster := info.Spec.Account.GeneratedClusterId
	namespace := namespaceRole{namespace: "team", role: member}
	otherCluster := "other-workspace"
	foreign := &fga.TupleKey{User: "user:other", Relation: "assignee", Object: namespace.roleObject(otherCluster)}
	store.tuples[storeTupleID("store", foreign)] = foreign
	binding := pmauthorization.NewNamespaceBinding(namespace.namespace, "grant", namespace.role, "alice")

	require.NoError(t, NewFGA(store, "").Sync(t.Context(), info, nil, []rbacv1.RoleBinding{*binding}))
	require.Equal(t, 0, store.scans)
	require.True(t, store.has("store", "user:alice", "assignee", namespace.roleObject(cluster)))
	link := namespace.link(cluster)
	require.True(t, store.has("store", link.User, link.Relation, link.Object))
	restarted := NewFGA(store, "").(*openFGA)
	clusters, _, err := restarted.sweepNamespaces(t.Context(), "store", map[string]bool{cluster: true})
	require.NoError(t, err)
	require.Equal(t, []string{cluster}, clusters)
	require.NoError(t, restarted.Sync(t.Context(), info, nil, nil))
	require.False(t, store.has("store", "user:alice", "assignee", namespace.roleObject(cluster)))
	require.False(t, store.has("store", link.User, link.Relation, link.Object))
	require.True(t, store.has("store", foreign.User, foreign.Relation, foreign.Object))
}
