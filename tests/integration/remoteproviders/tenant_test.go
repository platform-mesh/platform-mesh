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

package remoteproviders

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/fixtures"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"
	agentcrds "go.platform-mesh.io/remote-providers-agent-operator/config/crd"
	tenantctrl "go.platform-mesh.io/remote-providers-agent-operator/pkg/controller/tenant"
	tenantconnectionctrl "go.platform-mesh.io/remote-providers-agent-operator/pkg/controller/tenantconnection"
	"go.platform-mesh.io/remote-providers-agent-server/pkg/server"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
	"github.com/kcp-dev/sdk/apis/core"
)

const (
	defaultTestTimeout  = 15 * time.Second
	defaultTickInterval = 250 * time.Millisecond

	// workspaceName is the kcp workspace the suite reconciles in. Fixed
	// so re-runs against the shared kcp reuse it.
	workspaceName = "remote-providers-integration"

	// testNamespace is the agents' namespace: the registration token and
	// kubeconfig Secrets live there.
	testNamespace = "default"

	tenantCRDName           = "tenants.remote.providers.platform-mesh.io"
	tenantConnectionCRDName = "tenantconnections.remote.providers.platform-mesh.io"
)

// env is what the subtests share: a client into the test workspace and
// the admin REST config used to bootstrap SA tokens.
type env struct {
	cl ctrlruntimeclient.Client
	// mgrCl is the controllers' manager client. Its cache indexes Tenants
	// by tokenID, as remote-providers-agent-server's does.
	mgrCl    ctrlruntimeclient.Client
	adminCfg *rest.Config
}

func TestRemoteProviders(t *testing.T) {
	e := setup(t)

	t.Run("TenantMintsSecret", func(t *testing.T) { testTenantMintsSecret(t, e) })
	t.Run("TenantRotatesOnSecretDeletion", func(t *testing.T) { testTenantRotatesOnSecretDeletion(t, e) })
	t.Run("TenantConnectionRevokesAndRecovers", func(t *testing.T) { testTenantConnectionRevokesAndRecovers(t, e) })
	t.Run("TenantConnectionRenewsExpiringToken", func(t *testing.T) { testTenantConnectionRenewsExpiringToken(t, e) })
	t.Run("TenantConnectionDeletionDeletesSecret", func(t *testing.T) { testTenantConnectionDeletionDeletesSecret(t, e) })
	t.Run("HandlerDeliversKubeconfig", func(t *testing.T) { testHandlerDeliversKubeconfig(t, e) })
}

// setup creates a kcp workspace, installs the Tenant and TenantConnection
// CRDs, starts the controllers in-process against that workspace and ensures
// the test namespace exists.
func setup(t *testing.T) *env {
	t.Helper()
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))

	kcpEnv, err := kcp.Default(t.Context())
	require.NoError(t, err)

	s := scheme.New(t, remotev1alpha1.AddToScheme, rbacv1.AddToScheme)

	wsPath := core.RootCluster.Path().Join(workspaceName)
	_, err = kcpEnv.CreateWorkspace(t.Context(), wsPath.String(), kcptc.WaitForReachable())
	require.NoError(t, err, "creating workspace %s", wsPath)

	cl, err := kcpEnv.Client(wsPath.String(), ctrlruntimeclient.Options{Scheme: s})
	require.NoError(t, err)

	fixtures.ApplyFS(t, cl, agentcrds.Resources, "*.yaml")
	wait.CRDEstablished(t, cl, tenantCRDName)
	wait.CRDEstablished(t, cl, tenantConnectionCRDName)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNamespace}}
	fixtures.Apply(t, cl, ns)

	mgrCl := startControllers(t, kcpEnv, wsPath.String(), s)

	return &env{cl: cl, mgrCl: mgrCl, adminCfg: kcpEnv.RESTConfig(wsPath.String())}
}

// startControllers runs the Tenant and TenantConnection reconcilers
// against the workspace at path, the way
// remote-providers-agent-operator's cmd does, and returns the manager's
// client.
func startControllers(t *testing.T, kcpEnv *kcptc.Instance, path string, s *runtime.Scheme) ctrlruntimeclient.Client {
	t.Helper()
	mgr, err := ctrl.NewManager(kcpEnv.RESTConfig(path), ctrl.Options{
		Scheme: s,
		Cache: cache.Options{
			ByObject: map[ctrlruntimeclient.Object]cache.ByObject{
				&corev1.Secret{}: {Namespaces: map[string]cache.Config{testNamespace: {}}},
			},
		},
		Metrics:        metricsserver.Options{BindAddress: "0"},
		LeaderElection: false,
		BaseContext:    t.Context,
	})
	require.NoError(t, err)

	require.NoError(t, mgr.GetFieldIndexer().IndexField(t.Context(), &remotev1alpha1.Tenant{}, server.TenantTokenIDField, server.TenantTokenID))

	require.NoError(t, (&tenantctrl.Reconciler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Namespace: testNamespace,
	}).SetupWithManager(mgr))

	require.NoError(t, (&tenantconnectionctrl.Reconciler{
		Client:                   mgr.GetClient(),
		Scheme:                   mgr.GetScheme(),
		Namespace:                testNamespace,
		AllowPrivateKCPAddresses: true,
		// Renew every token on sight: kcp's shortest token lives 10 minutes,
		// and the tests do not wait for 20% of that to be left.
		RenewalThresholdFraction: 1,
	}).SetupWithManager(mgr))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("manager exited with error: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Errorf("manager did not stop within 30s")
		}
	})

	synced := make(chan bool, 1)
	go func() { synced <- mgr.GetCache().WaitForCacheSync(ctx) }()
	select {
	case ok := <-synced:
		require.True(t, ok, "manager cache did not sync")
	case err := <-done:
		done <- err
		require.NoError(t, err, "manager exited before its cache synced")
	}
	return mgr.GetClient()
}

// testTenantMintsSecret: creating a Tenant results in a Secret with the
// registration token, status.tokenID set and Ready=True.
func testTenantMintsSecret(t *testing.T, e *env) {
	ctx := t.Context()
	name := "test-tenant-mint"
	tenant := &remotev1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name},
	}
	require.NoError(t, e.cl.Create(ctx, tenant))

	// Secret appears with token data and the token-id label.
	var tokenID string
	wait.Until(t, func() bool {
		secret := &corev1.Secret{}
		if err := e.cl.Get(ctx, types.NamespacedName{Name: remotev1alpha1.RegistrationTokenSecretName(name), Namespace: testNamespace}, secret); err != nil {
			return false
		}
		tokenID = secret.Labels[remotev1alpha1.TokenIDLabelKey]
		return tokenID != "" && len(secret.Data[remotev1alpha1.RegistrationTokenSecretKey]) > 0
	}, defaultTestTimeout, defaultTickInterval, "registration-token Secret should be minted")

	// Status mirrors the Secret: tokenID set, Ready=True.
	updated := &remotev1alpha1.Tenant{}
	wait.Until(t, func() bool {
		if err := e.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, updated); err != nil {
			return false
		}
		return updated.Status.TokenID == tokenID &&
			apimeta.IsStatusConditionTrue(updated.Status.Conditions, remotev1alpha1.TenantReady)
	}, defaultTestTimeout, defaultTickInterval, "Tenant should be Ready with matching tokenID")

	cond := apimeta.FindStatusCondition(updated.Status.Conditions, remotev1alpha1.TenantReady)
	require.NotNil(t, cond)
	assert.Equal(t, remotev1alpha1.TenantReadyReason, cond.Reason)
}

// testTenantRotatesOnSecretDeletion: deleting the registration-token
// Secret rotates the token. The next reconcile creates a new token and
// status.tokenID follows.
func testTenantRotatesOnSecretDeletion(t *testing.T, e *env) {
	ctx := t.Context()
	name := "test-tenant-rotate"
	tenant := &remotev1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: name},
	}
	require.NoError(t, e.cl.Create(ctx, tenant))

	secretKey := types.NamespacedName{Name: remotev1alpha1.RegistrationTokenSecretName(name), Namespace: testNamespace}

	var firstTokenID string
	var firstToken []byte
	wait.Until(t, func() bool {
		secret := &corev1.Secret{}
		if err := e.cl.Get(ctx, secretKey, secret); err != nil {
			return false
		}
		firstTokenID = secret.Labels[remotev1alpha1.TokenIDLabelKey]
		firstToken = secret.Data[remotev1alpha1.RegistrationTokenSecretKey]
		return firstTokenID != "" && len(firstToken) > 0
	}, defaultTestTimeout, defaultTickInterval, "initial registration-token Secret should be minted")

	// Delete the Secret to rotate the token.
	toDelete := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretKey.Name, Namespace: secretKey.Namespace}}
	require.NoError(t, e.cl.Delete(ctx, toDelete))

	// A fresh Secret appears with a different tokenID and a different token.
	var secondTokenID string
	wait.Until(t, func() bool {
		secret := &corev1.Secret{}
		if err := e.cl.Get(ctx, secretKey, secret); err != nil {
			return false
		}
		secondTokenID = secret.Labels[remotev1alpha1.TokenIDLabelKey]
		if secondTokenID == "" || secondTokenID == firstTokenID {
			return false
		}
		newToken := secret.Data[remotev1alpha1.RegistrationTokenSecretKey]
		return len(newToken) > 0 && string(newToken) != string(firstToken)
	}, defaultTestTimeout, defaultTickInterval, "rotated registration-token Secret should have a new tokenID")

	// Status catches up to the new tokenID and stays Ready.
	wait.Until(t, func() bool {
		cur := &remotev1alpha1.Tenant{}
		if err := e.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, cur); err != nil {
			return false
		}
		return cur.Status.TokenID == secondTokenID &&
			apimeta.IsStatusConditionTrue(cur.Status.Conditions, remotev1alpha1.TenantReady)
	}, defaultTestTimeout, defaultTickInterval, "Tenant status should track the rotated tokenID")
}
