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

package migrate

import (
	"context"
	"io"
	"strconv"
	"testing"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestAuthorizationCreatorHandoffPreservesUnrelatedTuples(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	creator := "creator@example.org"
	owner := "role:core_platform-mesh_io_account/parent/org/owner"
	assignee := pmopenfgav1alpha1.Tuple{User: "user:" + creator, Relation: "assignee", Object: owner}
	link := pmopenfgav1alpha1.Tuple{User: owner + "#assignee", Relation: "owner", Object: "core_platform-mesh_io_account:parent/org"}
	authenticated := pmopenfgav1alpha1.Tuple{User: "user:*", Relation: "assignee", Object: "role:authenticated"}
	store := &pmopenfgav1alpha1.Store{
		ObjectMeta: metav1.ObjectMeta{Name: "org"},
		Spec:       pmopenfgav1alpha1.StoreSpec{Tuples: []pmopenfgav1alpha1.Tuple{link, assignee, authenticated}},
		Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "store", ManagedTuples: []pmopenfgav1alpha1.Tuple{link, authenticated}},
	}
	// The creator grant was revoked before the migration. The old Store
	// spec can still express it, while the verified import copied none.
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "org"}, Spec: pmcorev1alpha1.AccountSpec{Creator: &creator}}
	c := fake.NewClientBuilder().WithScheme(rolloutScheme(t)).WithObjects(store, account).WithStatusSubresource(store, account).Build()
	inventory := &authorizationInventory{orgs: c, accounts: []migrationAccount{{
		parent: c, account: account, storeID: "store",
		info: pmcorev1alpha1.AccountLocation{Name: "org", Type: pmcorev1alpha1.AccountTypeOrg, OriginClusterId: "parent"},
	}}}
	require.NoError(t, inventory.releaseCreatorTuples(ctx))
	require.NoError(t, inventory.markCreators(ctx))
	require.NoError(t, inventory.releaseCreatorTuples(ctx))
	require.NoError(t, inventory.markCreators(ctx))

	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(store), store))
	require.Equal(t, []pmopenfgav1alpha1.Tuple{authenticated}, store.Spec.Tuples)
	require.Equal(t, []pmopenfgav1alpha1.Tuple{authenticated}, store.Status.ManagedTuples)
	require.NoError(t, c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(account), account))
	require.Equal(t, "true", account.Annotations[pmauthorization.CreatorPublishedAnnotation])
}

func TestAuthorizationInventoryBackfillsLegacyStoreIDs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	scheme := rolloutScheme(t)
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
	location := pmcorev1alpha1.AccountLocation{
		Name: "org", Type: pmcorev1alpha1.AccountTypeOrg, OriginClusterId: "orgs-cluster", GeneratedClusterId: "org-cluster",
	}
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: location.Name},
		Spec:       pmcorev1alpha1.AccountSpec{Type: location.Type},
	}
	workspace := &kcptenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: location.Name},
		Spec:       kcptenancyv1alpha1.WorkspaceSpec{Cluster: location.GeneratedClusterId},
		Status:     kcptenancyv1alpha1.WorkspaceStatus{Phase: kcpcorev1alpha1.LogicalClusterPhaseReady},
	}
	store := &pmopenfgav1alpha1.Store{
		ObjectMeta: metav1.ObjectMeta{Name: location.Name},
		Status:     pmopenfgav1alpha1.StoreStatus{StoreID: "existing-store"},
	}
	info := &pmcorev1alpha1.AccountInfo{
		ObjectMeta: metav1.ObjectMeta{Name: "account"},
		Spec:       pmcorev1alpha1.AccountInfoSpec{Account: location, Organization: location},
	}
	pending := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: "new-request"}}
	orgs := fake.NewClientBuilder().WithScheme(scheme).WithObjects(account, workspace, store).Build()
	child := fake.NewClientBuilder().WithScheme(scheme).WithObjects(info).Build()
	clientFor := func(cluster string) (ctrlruntimeclient.Client, error) {
		require.Equal(t, location.GeneratedClusterId, cluster)
		return child, nil
	}
	inventory := &authorizationInventory{orgs: orgs}
	require.NoError(t, inventory.collect(ctx, clientFor, orgs, true, migrationOrganization{}))
	require.NoError(t, orgs.Create(ctx, pending))
	require.ErrorContains(t, inventory.collect(ctx, clientFor, orgs, true, migrationOrganization{}), "resolving the workspace")
	require.NotEmpty(t, inventory.accounts)
	require.Equal(t, "existing-store", inventory.accounts[0].storeID)
	require.NoError(t, child.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(info), info))
	require.Equal(t, "existing-store", info.Spec.FGA.Store.Id)
}

func rolloutScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	require.NoError(t, pmopenfgav1alpha1.AddToScheme(scheme))
	return scheme
}

type roleStore struct {
	fga.OpenFGAServiceClient
	tuples []*fga.TupleKey
	scans  int
}

func (s *roleStore) Read(_ context.Context, req *fga.ReadRequest, _ ...grpc.CallOption) (*fga.ReadResponse, error) {
	index := 0
	if req.ContinuationToken == "" {
		s.scans++
	} else {
		index, _ = strconv.Atoi(req.ContinuationToken)
	}
	page := &fga.ReadResponse{Tuples: []*fga.Tuple{{Key: s.tuples[index]}}}
	if index+1 < len(s.tuples) {
		page.ContinuationToken = strconv.Itoa(index + 1)
	}
	return page, nil
}

func TestImportRoleAssignments(t *testing.T) {
	scheme := rolloutScheme(t)
	parent := fake.NewClientBuilder().WithScheme(scheme).Build()
	child := fake.NewClientBuilder().WithScheme(scheme).Build()
	inventory := authorizationInventory{accounts: []migrationAccount{
		{child: parent, storeID: "org", info: pmcorev1alpha1.AccountLocation{GeneratedClusterId: "parent", OriginClusterId: "orgs", Name: "parent"}},
		{child: child, storeID: "org", info: pmcorev1alpha1.AccountLocation{GeneratedClusterId: "child", OriginClusterId: "parent", Name: "team"}},
	}}
	const role = "role:core_platform-mesh_io_account/parent/team/owner"
	const namespaceRole = "role:core_namespace/parent/team/member"
	store := &roleStore{tuples: []*fga.TupleKey{
		{User: "user:legacy.alice", Relation: "assignee", Object: role},
		{User: namespaceRole + "#assignee", Relation: "member", Object: "core_namespace:parent/team"},
		{User: "user:revoked", Relation: "assignee", Object: "role:core_platform-mesh_io_account/parent/team/member"},
		{User: role + "#assignee", Relation: "owner", Object: "core_platform-mesh_io_account:parent/team"},
		{User: "user:bob", Relation: "assignee", Object: namespaceRole},
	}}
	for pass := 1; pass <= 2; pass++ {
		require.NoError(t, inventory.importRoles(t.Context(), store))
		require.Equal(t, pass, store.scans)
		var accounts rbacv1.ClusterRoleBindingList
		require.NoError(t, child.List(t.Context(), &accounts))
		require.Len(t, accounts.Items, 1)
		require.Equal(t, "legacy.alice", accounts.Items[0].Subjects[0].Name)
		var namespaces rbacv1.RoleBindingList
		require.NoError(t, parent.List(t.Context(), &namespaces))
		require.Len(t, namespaces.Items, 1)
		require.Equal(t, "team", namespaces.Items[0].Namespace)
		require.Equal(t, "bob", namespaces.Items[0].Subjects[0].Name)
	}
	store.tuples[0].User = "user:*"
	require.ErrorContains(t, inventory.importRoles(t.Context(), store), "cannot be represented")
	store.tuples[0].User = "user:collision"
	binding := pmauthorization.NewBinding(pmauthorization.RoleAssignmentBindingName("owner", "collision"), "owner", "different")
	require.NoError(t, child.Create(t.Context(), binding))
	require.ErrorContains(t, inventory.importRoles(t.Context(), store), "does not match")
}

func TestStopAuthorizationWriters(t *testing.T) {
	ctx := t.Context()
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iam-service", Namespace: "mesh"}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To(int32(3))}}
	e := Env{kube: kubefake.NewClientset(deployment), Namespace: "mesh", out: io.Discard}
	require.NoError(t, e.stopAuthorizationWriters(ctx))
	require.NoError(t, e.stopAuthorizationWriters(ctx))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "terminating", Labels: map[string]string{"service": "pm-openfga-operator-controller"}}}
	_, err := e.kube.CoreV1().Pods(e.Namespace).Create(ctx, pod, metav1.CreateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, e.requireStoppedWriters(ctx), "terminating")
}

func TestResumeAuthorization(t *testing.T) {
	ctx := t.Context()
	mesh := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "core.platform-mesh.io/v1alpha1", "kind": "PlatformMesh",
		"metadata": map[string]any{"name": platformMesh, "namespace": "mesh", "annotations": map[string]any{pmauthorization.MigratedBackendAnnotation: "openfga"}},
		"status":   map[string]any{"authorization": map[string]any{"backend": "openfga"}},
	}}
	controller := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "authorization-controller", Namespace: "mesh"}}
	writer := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "iam-service", Namespace: "mesh", Annotations: map[string]string{previousReplicas: "3"}}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To(int32(0))}}
	e := Env{Namespace: "mesh", out: io.Discard, kube: kubefake.NewClientset(controller, writer), dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())}
	_, err := e.dynamic.Resource(platformMeshGVR).Namespace(e.Namespace).Create(ctx, mesh, metav1.CreateOptions{})
	require.NoError(t, err)
	require.ErrorContains(t, resumeAuthorization(ctx, &e), "not yet available")
	deployments := e.kube.AppsV1().Deployments(e.Namespace)
	controller.Status.AvailableReplicas = 1
	_, err = deployments.UpdateStatus(ctx, controller, metav1.UpdateOptions{})
	require.NoError(t, err)
	writer.Status.AvailableReplicas = 1
	_, err = deployments.UpdateStatus(ctx, writer, metav1.UpdateOptions{})
	require.NoError(t, err)
	require.NoError(t, resumeAuthorization(ctx, &e))
	require.NoError(t, resumeAuthorization(ctx, &e))
	restored, err := deployments.Get(ctx, writer.Name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, int32(3), *restored.Spec.Replicas)
	require.NotContains(t, restored.Annotations, previousReplicas)
}

func TestFrozenAccountInventory(t *testing.T) {
	original := migrationAccount{
		account: &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{UID: "original", Annotations: map[string]string{pmauthorization.CreatorPublishedAnnotation: "true"}}},
		info:    pmcorev1alpha1.AccountLocation{GeneratedClusterId: "workspace"},
		storeID: "store",
	}
	before := authorizationInventory{accounts: []migrationAccount{original}}
	require.True(t, before.sameAccounts(&before))
	require.False(t, before.sameAccounts(&authorizationInventory{}))
	for name, change := range map[string]func(*migrationAccount){
		"recreated": func(a *migrationAccount) { a.account.UID = "replacement" },
		"workspace": func(a *migrationAccount) { a.info.GeneratedClusterId = "other" },
		"store":     func(a *migrationAccount) { a.storeID = "other" },
		"creator":   func(a *migrationAccount) { a.account.Annotations = nil },
	} {
		t.Run(name, func(t *testing.T) {
			changed := original
			changed.account = original.account.DeepCopy()
			change(&changed)
			require.False(t, before.sameAccounts(&authorizationInventory{accounts: []migrationAccount{changed}}))
		})
	}
}
