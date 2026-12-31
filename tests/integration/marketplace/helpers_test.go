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

package marketplace

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/marketplace-operator/app"
	"go.platform-mesh.io/platform-mesh/tests/framework/fixtures"
	"go.platform-mesh.io/platform-mesh/tests/framework/manager"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptesting "github.com/kcp-dev/sdk/testing"
)

const (
	policiesExport  = "administration.marketplace.platform-mesh.io"
	tenancyExport   = "tenancy.marketplace.platform-mesh.io"
	providersExport = "providers.marketplace.platform-mesh.io"

	bindGroupPrefix = "system:kcp:apibinding:cluster:"
)

type workspace struct {
	path    string
	cluster string
	client  ctrlruntimeclient.Client
}

func (w workspace) bindGroup() string {
	return bindGroupPrefix + w.cluster
}

func startController(t *testing.T, instance *kcptc.Instance, platform *fixtures.Platform) {
	t.Helper()
	manager.SetLogger()
	mgr, err := app.NewManager(instance.RESTConfig(platform.System.String()), mcmanager.Options{
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	require.NoError(t, err, "building the manager against %s, which holds the three marketplace exports", platform.System)
	manager.Start(t, mgr)
}

func createWorkspace(t *testing.T, instance *kcptc.Instance, path, shard string) workspace {
	t.Helper()
	created, err := instance.CreateWorkspace(t.Context(), path, kcptc.With(kcptesting.WithShard(shard)), kcptc.WaitForReachable())
	require.NoError(t, err, "creating workspace %s on shard %s", path, shard)
	cl, err := instance.Client(created.String(), ctrlruntimeclient.Options{Scheme: scheme.New(t, pmmarketplacev1alpha1.AddToScheme)})
	require.NoError(t, err, "building a client for %s", created)
	cluster := &kcpcorev1alpha1.LogicalCluster{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, cluster), "reading the LogicalCluster of %s", created)
	return workspace{path: created.String(), cluster: logicalcluster.From(cluster).String(), client: cl}
}

func createExport(t *testing.T, ws workspace, name string) {
	t.Helper()
	export := &kcpapisv1alpha2.APIExport{ObjectMeta: metav1.ObjectMeta{Name: name}}
	require.NoError(t, ws.client.Create(t.Context(), export), "creating APIExport %s in %s", name, ws.path)
}

// bindProvidersExport lets the marketplace write RBAC in the provider workspace.
func bindProvidersExport(t *testing.T, platform *fixtures.Platform, ws workspace) {
	t.Helper()
	bindExport(t, platform, ws, providersExport)
}

// bindTenancyExport lets the marketplace read the workspace path and ID.
func bindTenancyExport(t *testing.T, platform *fixtures.Platform, ws workspace) {
	t.Helper()
	bindExport(t, platform, ws, tenancyExport)
}

// bindPoliciesExport makes the Policy kind available in the workspace.
func bindPoliciesExport(t *testing.T, platform *fixtures.Platform, ws workspace) {
	t.Helper()
	bindExport(t, platform, ws, policiesExport)
}

func bindExport(t *testing.T, platform *fixtures.Platform, ws workspace, name string) {
	t.Helper()
	export := &kcpapisv1alpha2.APIExport{}
	require.NoError(t, platform.SystemClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, export), "reading APIExport %s in %s", name, platform.System)
	wait.Eventually(t, func() (bool, string) {
		err := ws.client.Create(t.Context(), fixtures.BindingFor(export, platform.System))
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return false, err.Error()
		}
		return true, ""
	}, wait.Timeout, wait.Tick, "APIBinding %s should be created in %s once the bind permission has reached its shard", name, ws.path)
	wait.APIBindingBound(t, ws.client, name)
}

func createPolicy(t *testing.T, ws workspace, name string, spec pmmarketplacev1alpha1.PolicySpec) {
	t.Helper()
	wait.Eventually(t, func() (bool, string) {
		err := ws.client.Create(t.Context(), &pmmarketplacev1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return false, err.Error()
		}
		return true, ""
	}, wait.Timeout, wait.Tick, "policy %s should be created in %s once the workspace serves %s", name, ws.path, policiesExport)
}

func waitReady(t *testing.T, ws workspace, name string) metav1.Condition {
	t.Helper()
	policy := wait.For(t, wait.Timeout, wait.Tick, "policy "+name+" in "+ws.path+" should be Ready", func() (*pmmarketplacev1alpha1.Policy, error) {
		policy := &pmmarketplacev1alpha1.Policy{}
		if err := ws.client.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, policy); err != nil {
			return nil, err
		}
		return policy, wait.CheckReadyAt(policy.Status.Conditions, policy.Generation)
	})
	return *meta.FindStatusCondition(policy.Status.Conditions, "Ready")
}

func deleteClusterRoleBinding(t *testing.T, ws workspace, name string) {
	t.Helper()
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name}}
	require.NoError(t, ws.client.Delete(t.Context(), binding), "deleting ClusterRoleBinding %s in %s", name, ws.path)
}

func waitForSubjects(t *testing.T, ws workspace, name string, count int) []string {
	t.Helper()
	msg := fmt.Sprintf("ClusterRoleBinding %s in %s should name %d subjects", name, ws.path, count)
	binding := wait.For(t, wait.Timeout, wait.Tick, msg, func() (*rbacv1.ClusterRoleBinding, error) {
		binding := &rbacv1.ClusterRoleBinding{}
		err := ws.client.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, binding)
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %w", wait.ErrNotReady, err)
		}
		if err != nil {
			return nil, err
		}
		if len(binding.Subjects) != count {
			return nil, fmt.Errorf("%w: it names %d", wait.ErrNotReady, len(binding.Subjects))
		}
		return binding, nil
	})
	names := make([]string, 0, len(binding.Subjects))
	for _, subject := range binding.Subjects {
		names = append(names, subject.Name)
	}
	return names
}
