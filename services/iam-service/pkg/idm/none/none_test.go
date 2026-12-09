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

package none

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	appcontext "go.platform-mesh.io/iam-service/pkg/context"
	"go.platform-mesh.io/iam-service/pkg/graph"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func orgContext() context.Context {
	return appcontext.SetKCPContext(context.Background(), appcontext.KCPContext{OrganizationName: "acme"})
}

func TestUserByMail(t *testing.T) {
	d := NewFromRoleAssignments(nil, nil)

	user, err := d.UserByMail(context.Background(), " alice@example.com ")
	require.NoError(t, err)
	assert.Equal(t, &graph.User{UserID: "alice@example.com", Email: "alice@example.com"}, user)

	user, err = d.UserByMail(context.Background(), "")
	require.NoError(t, err)
	assert.Nil(t, user)
}

func TestGetUsersRequiresKCPContext(t *testing.T) {
	_, err := NewFromRoleAssignments(nil, nil).GetUsers(t.Context())
	require.Error(t, err)
}

func TestEnrichUserRoles(t *testing.T) {
	userRoles := []*graph.UserRoles{
		{User: &graph.User{Email: "alice@example.com"}},
		{User: &graph.User{UserID: "kept", Email: "bob@example.com"}},
		{},
		nil,
	}

	require.NoError(t, NewFromRoleAssignments(nil, nil).EnrichUserRoles(context.Background(), userRoles))
	assert.Equal(t, "alice@example.com", userRoles[0].User.UserID)
	assert.Nil(t, userRoles[0].User.FirstName)
	assert.Equal(t, "kept", userRoles[1].User.UserID)
}

func TestTenantRetriever(t *testing.T) {
	tenant, err := TenantRetriever{}.GetIDMTenant("http://127.0.0.1:8080/oidc")
	require.NoError(t, err)
	assert.Empty(t, tenant)
}

type testWorkspaces map[multicluster.ClusterName]ctrlruntimeclient.Client

func (w testWorkspaces) New(_ context.Context, name multicluster.ClusterName) (ctrlruntimeclient.Client, error) {
	if c := w[name]; c != nil {
		return c, nil
	}
	return nil, assert.AnError
}

func TestRoleAssignmentDirectoryUsesOnlyActiveSubjectsInRequestOrganization(t *testing.T) {
	s := runtime.NewScheme()
	require.NoError(t, pmcorev1alpha1.AddToScheme(s))
	require.NoError(t, rbacv1.AddToScheme(s))
	assignment := func(name, subject string) *rbacv1.ClusterRoleBinding {
		return pmauthorization.NewBinding(name, pmauthorization.Member, subject)
	}
	inherited := assignment("inherited", "ignored@example.com")
	inherited.Labels[pmauthorization.InheritedLabel] = "true"
	bob := assignment("bob", "bob@example.com")
	bob.Subjects = append(bob.Subjects, rbacv1.Subject{Kind: rbacv1.GroupKind, Name: "group@example.com"})
	revoked := assignment("revoked", "revoked@example.com")
	now := metav1.Now()
	revoked.Finalizers = []string{"projection"}
	revoked.DeletionTimestamp = &now
	client := func(objects ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
		return fake.NewClientBuilder().WithScheme(s).WithObjects(objects...).Build()
	}
	ws := testWorkspaces{
		"root:orgs:acme":       client(assignment("alice", "alice@example.com"), &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "child"}, Status: pmcorev1alpha1.AccountStatus{Conditions: []metav1.Condition{{Type: "Ready", Status: metav1.ConditionTrue}}}}, &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "pending"}}),
		"root:orgs:acme:child": client(assignment("also-alice", "alice@example.com"), bob, inherited, revoked),
		"root:orgs:other":      client(assignment("other", "other@example.com")),
	}
	result, err := NewFromRoleAssignments(ws, ws).GetUsers(orgContext())
	require.NoError(t, err)
	require.Equal(t, []*graph.User{newUser("alice@example.com"), newUser("bob@example.com")}, result)
	delete(ws, "root:orgs:acme:child")
	_, err = NewFromRoleAssignments(ws, ws).GetUsers(orgContext())
	require.ErrorIs(t, err, assert.AnError)
}
