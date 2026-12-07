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

package provider

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	testCluster        = "user1"
	testProvider       = "p1"
	testWorkspace      = testProvider + "-" + testCluster
	testWorkspacePath  = "root:providers:" + testWorkspace
	testProviderLC     = "providerlc"
	testServerURL      = "https://kcp.example.com"
	testCA             = "ca-data"
	testTokenLifetime  = time.Hour
	testKubeconfigName = testProvider + "-provider-kubeconfig"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(pmprovidersv1alpha1.AddToScheme(s))
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(s))
	return s
}

// fakeKCP is an mcclient.ClusterClient over one fake client per workspace path.
type fakeKCP map[string]ctrlruntimeclient.Client

func (f fakeKCP) Cluster(path logicalcluster.Path) ctrlruntimeclient.Client {
	cl, ok := f[path.String()]
	if !ok {
		panic(fmt.Sprintf("no fake client for %s", path))
	}
	return cl
}

// fakeMinter issues numbered tokens and records how often it was called.
type fakeMinter struct {
	t     *testing.T
	now   func() time.Time
	calls int
	// maxLifetime, if set, caps the requested lifetime like kcp may do.
	maxLifetime time.Duration
}

func (m *fakeMinter) mint(ctx context.Context, cl ctrlruntimeclient.Client, sa *corev1.ServiceAccount, expiration time.Duration) (*authenticationv1.TokenRequest, error) {
	// The ServiceAccount reconciler runs before the kubeconfig reconciler.
	require.NoError(m.t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(sa), &corev1.ServiceAccount{}))
	if m.maxLifetime > 0 {
		expiration = min(expiration, m.maxLifetime)
	}
	m.calls++
	return &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
		Token:               fmt.Sprintf("token-%d", m.calls),
		ExpirationTimestamp: metav1.NewTime(m.now().Add(expiration)),
	}}, nil
}

type fixture struct {
	t          *testing.T
	controller *Controller
	user       ctrlruntimeclient.Client // the user's workspace
	providers  ctrlruntimeclient.Client // root:providers
	workspace  ctrlruntimeclient.Client // the provider workspace
	minter     *fakeMinter
	now        time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	s := testScheme(t)
	f := &fixture{
		t:         t,
		user:      fake.NewClientBuilder().WithScheme(s).Build(),
		providers: fake.NewClientBuilder().WithScheme(s).Build(),
		workspace: fake.NewClientBuilder().WithScheme(s).Build(),
		now:       time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
	now := func() time.Time { return f.now }
	f.minter = &fakeMinter{t: t, now: now}
	kcpClient := fakeKCP{
		"root:providers":  f.providers,
		testWorkspacePath: f.workspace,
	}
	opts := Options{
		ProvidersWorkspace: DefaultProvidersWorkspace,
		FrontProxyURL:      testServerURL,
		TokenExpiration:    testTokenLifetime,
	}
	f.controller = &Controller{opts: opts, reconcilers: newReconcilers(kcpClient, opts, f.minter.mint, now)}
	return f
}

func newProvider() *pmprovidersv1alpha1.Provider {
	return &pmprovidersv1alpha1.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       testProvider,
			Generation: 3,
			Finalizers: []string{finalizer},
		},
	}
}

func (f *fixture) reconcile(provider *pmprovidersv1alpha1.Provider) (time.Duration, error) {
	f.t.Helper()
	ctx := mccontext.WithCluster(context.Background(), testCluster)
	res, err := f.controller.reconcile(ctx, f.user, provider)
	return res.RequeueAfter, err
}

// readyWorkspace marks the provider workspace Ready and publishes the root CA in it.
func (f *fixture) readyWorkspace() {
	f.t.Helper()
	ctx := context.Background()
	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(f.t, f.providers.Get(ctx, ctrlruntimeclient.ObjectKey{Name: testWorkspace}, ws))
	ws.Spec.Cluster = testProviderLC
	ws.Status.Phase = kcpcorev1alpha1.LogicalClusterPhaseReady
	require.NoError(f.t, f.providers.Update(ctx, ws))
	require.NoError(f.t, f.workspace.Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: rootCAConfigMapName, Namespace: providerSANamespace},
		Data:       map[string]string{"ca.crt": testCA},
	}))
}

// readyProvider reconciles a Provider until its kubeconfig is issued.
func (f *fixture) readyProvider() *pmprovidersv1alpha1.Provider {
	f.t.Helper()
	provider := newProvider()
	_, err := f.reconcile(provider)
	require.NoError(f.t, err)
	f.readyWorkspace()
	_, err = f.reconcile(provider)
	require.NoError(f.t, err)
	requireCondition(f.t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderReadyReason)
	return provider
}

func (f *fixture) kubeconfigSecret(name string) *corev1.Secret {
	f.t.Helper()
	secret := &corev1.Secret{}
	require.NoError(f.t, f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Namespace: "default", Name: name}, secret))
	return secret
}

func requireCondition(t *testing.T, provider *pmprovidersv1alpha1.Provider, condType string, status metav1.ConditionStatus, reason string) {
	t.Helper()
	c := apimeta.FindStatusCondition(provider.Status.Conditions, condType)
	require.NotNil(t, c, "condition %s", condType)
	assert.Equal(t, status, c.Status, "condition %s: %s", condType, c.Message)
	assert.Equal(t, reason, c.Reason, "condition %s: %s", condType, c.Message)
	assert.Equal(t, provider.Generation, c.ObservedGeneration, "condition %s", condType)
}

func TestReconcileAddsFinalizerBeforeAnythingElse(t *testing.T) {
	f := newFixture(t)
	provider := newProvider()
	provider.Finalizers = nil

	requeue, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, []string{finalizer}, provider.Finalizers)
	assert.Zero(t, requeue, "the finalizer patch triggers the next reconciliation")
	err = f.providers.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testWorkspace}, &kcptenancyv1alpha1.Workspace{})
	assert.True(t, apierrors.IsNotFound(err), "no workspace before the finalizer is persisted")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason)
}

func TestReconcileReplacesLegacyFinalizers(t *testing.T) {
	f := newFixture(t)
	provider := newProvider()
	provider.Finalizers = append([]string{"other"}, legacyFinalizers...)

	_, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, []string{"other", finalizer}, provider.Finalizers)
}

func TestReconcileCreatesWorkspaceAndWaitsForIt(t *testing.T) {
	f := newFixture(t)
	provider := newProvider()
	provider.Status.Phase = pmprovidersv1alpha1.ProviderPhaseReady //nolint:staticcheck // left behind by platform-mesh-operator

	requeue, err := f.reconcile(provider)
	require.NoError(t, err)

	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, f.providers.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testWorkspace}, ws))
	require.NotNil(t, ws.Spec.Type)
	assert.Equal(t, kcptenancyv1alpha1.WorkspaceTypeReference{Name: "provider", Path: "root"}, *ws.Spec.Type)

	assert.Equal(t, pollInterval, requeue)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderWorkspaceProvisioningReason)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason)
	assert.Nil(t, apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionKubeconfigReady))
	assert.Empty(t, provider.Status.Phase, "the deprecated phase is cleared") //nolint:staticcheck
	assert.Equal(t, provider.Generation, provider.Status.ObservedGeneration)
}

func TestReconcileIssuesKubeconfig(t *testing.T) {
	f := newFixture(t)
	provider := newProvider()
	_, err := f.reconcile(provider)
	require.NoError(t, err)
	f.readyWorkspace()

	requeue, err := f.reconcile(provider)
	require.NoError(t, err)

	ctx := context.Background()
	require.NoError(t, f.workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: "default", Name: testProvider + "-provider"}, &corev1.ServiceAccount{}))
	crb := &rbacv1.ClusterRoleBinding{}
	require.NoError(t, f.workspace.Get(ctx, ctrlruntimeclient.ObjectKey{Name: testProvider + "-provider"}, crb))
	assert.Equal(t, "cluster-admin", crb.RoleRef.Name)
	assert.Equal(t, []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: "default", Name: testProvider + "-provider"}}, crb.Subjects)

	secret := f.kubeconfigSecret(testKubeconfigName)
	assert.Equal(t, "token-1", string(secret.Data["token"]))
	assert.Equal(t, f.now.Format(time.RFC3339), secret.Annotations[tokenIssuedAtAnnotation])
	assert.Equal(t, f.now.Add(testTokenLifetime).Format(time.RFC3339), secret.Annotations[tokenExpiresAtAnnotation])
	kubeconfig, err := clientcmd.Load(secret.Data["kubeconfig"])
	require.NoError(t, err)
	kubeContext := kubeconfig.Contexts[kubeconfig.CurrentContext]
	require.NotNil(t, kubeContext)
	assert.Equal(t, testServerURL+"/clusters/"+testProviderLC, kubeconfig.Clusters[kubeContext.Cluster].Server)
	assert.Equal(t, testCA, string(kubeconfig.Clusters[kubeContext.Cluster].CertificateAuthorityData))
	assert.Equal(t, "token-1", kubeconfig.AuthInfos[kubeContext.AuthInfo].Token)
	assert.Equal(t, "token", kubeconfig.AuthInfos[kubeContext.AuthInfo].TokenFile)

	assert.Equal(t, &corev1.SecretReference{Namespace: "default", Name: testKubeconfigName}, provider.Status.ProviderKubeconfigSecretRef)
	assert.Equal(t, testTokenLifetime*2/3, requeue, "renew after two thirds of the lifetime")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderReadyReason)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderKubeconfigIssuedReason)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderReadyReason)
}

func TestReconcileWaitsForRootCA(t *testing.T) {
	f := newFixture(t)
	provider := newProvider()
	_, err := f.reconcile(provider)
	require.NoError(t, err)
	f.readyWorkspace()
	require.NoError(t, f.workspace.Delete(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: rootCAConfigMapName, Namespace: providerSANamespace},
	}))

	requeue, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, pollInterval, requeue)
	assert.Zero(t, f.minter.calls)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigPendingReason)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderNotReadyReason)
}

func TestReconcileRenewsTokenOnlyWhenDue(t *testing.T) {
	f := newFixture(t)
	provider := f.readyProvider()
	require.Equal(t, 1, f.minter.calls)

	f.now = f.now.Add(10 * time.Minute)
	requeue, err := f.reconcile(provider)
	require.NoError(t, err)
	assert.Equal(t, 1, f.minter.calls, "the token is still fresh")
	assert.Equal(t, 30*time.Minute, requeue, "requeued for when it is due")

	f.now = f.now.Add(30 * time.Minute)
	_, err = f.reconcile(provider)
	require.NoError(t, err)
	assert.Equal(t, 2, f.minter.calls)
	assert.Equal(t, "token-2", string(f.kubeconfigSecret(testKubeconfigName).Data["token"]))
}

func TestReconcileKeepsShortenedToken(t *testing.T) {
	f := newFixture(t)
	// A third of the requested lifetime or less used to be renewed on every reconcile.
	f.minter.maxLifetime = testTokenLifetime / 6
	provider := f.readyProvider()
	require.Equal(t, 1, f.minter.calls)

	requeue, err := f.reconcile(provider)
	require.NoError(t, err)
	assert.Equal(t, 1, f.minter.calls, "the token is still fresh")
	assert.Equal(t, f.minter.maxLifetime*2/3, requeue, "renew after two thirds of the granted lifetime")
}

func TestReconcileReissuesForNewHost(t *testing.T) {
	f := newFixture(t)
	provider := f.readyProvider()

	provider.Spec.HostOverride = "https://other.example.com"
	_, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, 2, f.minter.calls)
	kubeconfig, err := clientcmd.Load(f.kubeconfigSecret(testKubeconfigName).Data["kubeconfig"])
	require.NoError(t, err)
	assert.Equal(t, "https://other.example.com/clusters/"+testProviderLC, kubeconfig.Clusters["default-cluster"].Server)
}

func TestReconcileMovesKubeconfigSecret(t *testing.T) {
	f := newFixture(t)
	provider := f.readyProvider()

	provider.Spec.ProviderKubeconfigSecret = &pmprovidersv1alpha1.KubeconfigSecretSpec{Name: "moved", Namespace: "default", Key: "token"}
	_, err := f.reconcile(provider)
	require.NoError(t, err)

	err = f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Namespace: "default", Name: testKubeconfigName}, &corev1.Secret{})
	assert.True(t, apierrors.IsNotFound(err), "the old Secret is deleted")
	secret := f.kubeconfigSecret("moved")
	assert.NotEmpty(t, secret.Data["token"], "kubeconfig under the requested key")
	assert.NotEmpty(t, secret.Data["token-file"], "token next to it, under a key that does not collide")
	assert.Equal(t, &corev1.SecretReference{Namespace: "default", Name: "moved"}, provider.Status.ProviderKubeconfigSecretRef)
}

func TestReconcileDeletion(t *testing.T) {
	f := newFixture(t)
	provider := f.readyProvider()
	provider.Finalizers = append(provider.Finalizers, legacyFinalizers[0])
	provider.DeletionTimestamp = &metav1.Time{Time: f.now}

	// First round: the Secret goes, the workspace deletion starts.
	requeue, err := f.reconcile(provider)
	require.NoError(t, err)
	err = f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Namespace: "default", Name: testKubeconfigName}, &corev1.Secret{})
	assert.True(t, apierrors.IsNotFound(err), "the kubeconfig Secret is deleted")
	assert.Nil(t, provider.Status.ProviderKubeconfigSecretRef)
	assert.Equal(t, pollInterval, requeue, "waits for the workspace to be gone")
	assert.Contains(t, provider.Finalizers, finalizer, "kept until the workspace is gone")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason)

	// Second round: the (fake) workspace is gone, so are the finalizers.
	_, err = f.reconcile(provider)
	require.NoError(t, err)
	assert.Empty(t, provider.Finalizers)
}

func TestEarliest(t *testing.T) {
	assert.Equal(t, time.Duration(0), earliest(0, 0))
	assert.Equal(t, time.Second, earliest(0, time.Second))
	assert.Equal(t, time.Second, earliest(time.Second, 0))
	assert.Equal(t, time.Second, earliest(time.Minute, time.Second))
}
