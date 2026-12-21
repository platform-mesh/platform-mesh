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

package subroutines

import (
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestFreshAuthorizationRollout(t *testing.T) {
	t.Parallel()
	for _, backend := range []pmauthorization.Backend{pmauthorization.BackendOpenFGA, pmauthorization.BackendKube} {
		t.Run(string(backend), func(t *testing.T) {
			ctx := t.Context()
			cfg := &config.OperatorConfig{}
			cfg.KCP.Namespace = "mesh"
			instance := &pmcorev1alpha1.PlatformMesh{
				ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: "mesh"},
				Spec: pmcorev1alpha1.PlatformMeshSpec{
					Authorization: &pmcorev1alpha1.Authorization{Backend: backend},
				},
			}
			controller := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "authorization-controller", Namespace: instance.Namespace, Generation: 2},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, AvailableReplicas: 1},
			}
			c := fake.NewClientBuilder().WithScheme(rolloutScheme(t)).WithObjects(controller).Build()
			r := &DeploymentSubroutine{clientRuntime: c, cfgOperator: cfg}
			require.NoError(t, r.recordAuthorizationBackend(ctx, instance))
			require.Equal(t, backend, instance.Status.Authorization.Backend)
			require.False(t, instance.Status.Authorization.Existing)

			result, err := r.advanceAuthorizationRollout(ctx, instance)
			require.NoError(t, err)
			require.True(t, result.IsPending())
			require.Equal(t, pmcorev1alpha1.AuthorizationPreparing, instance.Status.Authorization.Phase)
			condition := meta.FindStatusCondition(instance.Status.Conditions, pmcorev1alpha1.AuthorizationBindingsMigrated)
			require.Equal(t, metav1.ConditionFalse, condition.Status)

			// A nonempty workspace status represents kcp bootstrap completion.
			instance.Status.KcpWorkspaces = []pmcorev1alpha1.KcpWorkspace{{}}
			for _, name := range []string{"authorization-controller-kubeconfig", "authorization-controller-read-kubeconfig"} {
				require.NoError(t, c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: cfg.KCP.Namespace, Name: name}}))
			}
			_, err = r.advanceAuthorizationRollout(ctx, instance)
			require.NoError(t, err)
			require.Equal(t, pmcorev1alpha1.AuthorizationActivating, instance.Status.Authorization.Phase)
			require.True(t, instance.AuthorizationBindingsReady())

			_, err = r.advanceAuthorizationRollout(ctx, instance)
			require.NoError(t, err)
			require.Equal(t, pmcorev1alpha1.AuthorizationActivating, instance.Status.Authorization.Phase)
			controller.Status.ObservedGeneration = controller.Generation
			require.NoError(t, c.Status().Update(ctx, controller))
			_, err = r.advanceAuthorizationRollout(ctx, instance)
			require.NoError(t, err)
			require.Equal(t, pmcorev1alpha1.AuthorizationActive, instance.Status.Authorization.Phase)

			instance.Spec.Authorization.Backend = pmauthorization.BackendKube
			if backend == pmauthorization.BackendKube {
				instance.Spec.Authorization.Backend = pmauthorization.BackendOpenFGA
			}
			require.ErrorContains(t, validateAuthorizationBackend(instance), "fixed at "+string(backend))
		})
	}
}

func TestAuthorizationMigrationInventoryPinsAccountAndStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	instance := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: "mesh", UID: "instance"}}
	account := &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{UID: "original"}}
	inventory := &authorizationInventory{accounts: []migrationAccount{{
		account: account,
		info:    pmcorev1alpha1.AccountLocation{Name: "account", GeneratedClusterId: "workspace", OriginClusterId: "parent"},
		storeID: "original-store",
	}}}
	r := &DeploymentSubroutine{clientRuntime: fake.NewClientBuilder().WithScheme(rolloutScheme(t)).Build()}
	require.NoError(t, r.storeAuthorizationInventory(ctx, instance, inventory))
	require.NoError(t, r.storeAuthorizationInventory(ctx, instance, inventory))
	inventory.accounts[0].storeID = "another-store"
	require.ErrorContains(t, r.storeAuthorizationInventory(ctx, instance, inventory), "inventory changed")
	inventory.accounts[0].storeID = "original-store"
	account.UID = "replacement"
	require.ErrorContains(t, r.storeAuthorizationInventory(ctx, instance, inventory), "inventory changed")
}

func TestAuthorizationMigrationWaitsForWriterPods(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	instance := &pmcorev1alpha1.PlatformMesh{
		ObjectMeta: metav1.ObjectMeta{Namespace: "mesh"},
		Spec: pmcorev1alpha1.PlatformMeshSpec{Services: &pmcorev1alpha1.ServicesConfiguration{
			IAMService: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
		}},
		Status: pmcorev1alpha1.PlatformMeshStatus{Authorization: &pmcorev1alpha1.AuthorizationStatus{Backend: pmauthorization.BackendOpenFGA}},
	}
	labels := map[string]string{"app": "iam-service"}
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "iam-service", Namespace: instance.Namespace, Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr.To(int32(0)), Selector: &metav1.LabelSelector{MatchLabels: labels}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1},
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "iam-service-old", Namespace: instance.Namespace, Labels: labels,
			DeletionTimestamp: ptr.To(metav1.Now()), Finalizers: []string{"test"}},
	}
	c := fake.NewClientBuilder().WithScheme(rolloutScheme(t)).WithObjects(deployment, pod).Build()
	r := &DeploymentSubroutine{clientRuntime: c}
	drained, err := r.authorizationWritersDrained(ctx, instance)
	require.NoError(t, err)
	require.False(t, drained)

	deployment.Status.ObservedGeneration = deployment.Generation
	require.NoError(t, c.Status().Update(ctx, deployment))
	drained, err = r.authorizationWritersDrained(ctx, instance)
	require.NoError(t, err)
	require.False(t, drained)

	pod.Finalizers = nil
	require.NoError(t, c.Update(ctx, pod))
	drained, err = r.authorizationWritersDrained(ctx, instance)
	require.NoError(t, err)
	require.True(t, drained)
}

func TestAuthorizationMigrationDrainsOpenFGADeployments(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		label string
	}{
		{name: "pm-openfga-operator", label: "app"},
		{name: "pm-openfga-operator-controller", label: "service"},
		{name: "pm-openfga-operator-initializer", label: "service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			instance := &pmcorev1alpha1.PlatformMesh{
				ObjectMeta: metav1.ObjectMeta{Namespace: "mesh"},
				Spec: pmcorev1alpha1.PlatformMeshSpec{Services: &pmcorev1alpha1.ServicesConfiguration{
					PMOpenFGAOperator: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
				}},
			}
			labels := map[string]string{tc.label: tc.name}
			deployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: instance.Namespace},
				Spec: appsv1.DeploymentSpec{
					Replicas: ptr.To(int32(0)),
					Selector: &metav1.LabelSelector{MatchLabels: labels},
				},
			}
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
				Name: tc.name + "-old", Namespace: instance.Namespace, Labels: labels,
			}}
			c := fake.NewClientBuilder().WithScheme(rolloutScheme(t)).WithObjects(deployment, pod).Build()
			r := &DeploymentSubroutine{clientRuntime: c}
			drained, err := r.authorizationWritersDrained(ctx, instance)
			require.NoError(t, err)
			require.False(t, drained)

			require.NoError(t, c.Delete(ctx, deployment))
			drained, err = r.authorizationWritersDrained(ctx, instance)
			require.NoError(t, err)
			require.False(t, drained)

			require.NoError(t, c.Delete(ctx, pod))
			drained, err = r.authorizationWritersDrained(ctx, instance)
			require.NoError(t, err)
			require.True(t, drained)
		})
	}
}

func TestAuthorizationMigrationKeepsAccountAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		podArgs   []string
		available int32
		want      bool
	}{
		{name: "serving paused webhook", podArgs: []string{"--migration-webhooks-only"}, available: 1, want: true},
		{name: "old pod still running", available: 1},
		{name: "webhook starting", podArgs: []string{"--migration-webhooks-only"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &pmcorev1alpha1.PlatformMesh{
				ObjectMeta: metav1.ObjectMeta{Namespace: "mesh"},
				Spec: pmcorev1alpha1.PlatformMeshSpec{Services: &pmcorev1alpha1.ServicesConfiguration{
					AccountOperator: &pmcorev1alpha1.ServiceConfiguration{Enabled: true},
				}},
			}
			labels := map[string]string{"app": "account-operator"}
			deployment := &appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Name: "account-operator", Namespace: instance.Namespace, Generation: 2},
				Spec: appsv1.DeploymentSpec{
					Replicas: ptr.To(int32(1)),
					Selector: &metav1.LabelSelector{MatchLabels: labels},
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
						{Name: "account-operator", Args: []string{"--webhooks-enabled", "--migration-webhooks-only"}},
					}}},
				},
				Status: appsv1.DeploymentStatus{ObservedGeneration: 2, AvailableReplicas: tc.available},
			}
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "account-operator-pod", Namespace: instance.Namespace, Labels: labels},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "account-operator", Args: tc.podArgs}}},
			}
			c := fake.NewClientBuilder().WithScheme(rolloutScheme(t)).WithObjects(deployment, pod).Build()
			r := &DeploymentSubroutine{clientRuntime: c}
			drained, err := r.authorizationWritersDrained(t.Context(), instance)
			require.NoError(t, err)
			require.Equal(t, tc.want, drained)
		})
	}
}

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
	require.NoError(t, inventory.handoffCreators(ctx, pmauthorization.BackendOpenFGA))
	require.NoError(t, inventory.handoffCreators(ctx, pmauthorization.BackendOpenFGA))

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
	orgs := fake.NewClientBuilder().WithScheme(scheme).WithObjects(account, workspace, store, pending).Build()
	child := fake.NewClientBuilder().WithScheme(scheme).WithObjects(info).Build()
	helper := mocks.NewKcpHelper(t)
	helper.EXPECT().NewKcpClient(mock.Anything, location.GeneratedClusterId).Return(child, nil)
	inventory := &authorizationInventory{orgs: orgs}

	require.NoError(t, inventory.collect(ctx, helper, &rest.Config{}, orgs, true, migrationOrganization{}))
	require.Len(t, inventory.accounts, 1)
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

func TestAuthorizationWriterDependencies(t *testing.T) {
	enabled := &pmcorev1alpha1.ServiceConfiguration{Enabled: true}
	for _, tc := range []struct {
		name      string
		services  pmcorev1alpha1.ServicesConfiguration
		backend   pmauthorization.Backend
		wantError bool
	}{
		{name: "IAM needs the controller", services: pmcorev1alpha1.ServicesConfiguration{IAMService: enabled}, wantError: true},
		{name: "account operator needs the controller", services: pmcorev1alpha1.ServicesConfiguration{AccountOperator: enabled}, wantError: true},
		{name: "OpenFGA writers need the controller", services: pmcorev1alpha1.ServicesConfiguration{PMOpenFGAOperator: enabled}, wantError: true},
		{name: "kube forces OpenFGA off", services: pmcorev1alpha1.ServicesConfiguration{PMOpenFGAOperator: enabled}, backend: pmauthorization.BackendKube},
		{name: "writers with controller", services: pmcorev1alpha1.ServicesConfiguration{IAMService: enabled, AuthorizationController: enabled}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instance := &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{Services: &tc.services}}
			if tc.backend != "" {
				instance.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: tc.backend}
			}
			err := validateAuthorizationBackend(instance)
			if tc.wantError {
				require.ErrorContains(t, err, "spec.services.authorization-controller")
			} else {
				require.NoError(t, err)
			}
		})
	}
}
