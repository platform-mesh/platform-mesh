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
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// fakeMinter issues numbered tokens and records what it was asked for. The fake
// client does not serve the TokenRequest subresource.
type fakeMinter struct {
	now   func() time.Time
	calls int
	// serviceAccount is the ServiceAccount of the last call.
	serviceAccount ctrlruntimeclient.ObjectKey
	// maxLifetime, if set, caps the requested lifetime like kcp may do.
	maxLifetime time.Duration
}

func (m *fakeMinter) mint(_ context.Context, _ ctrlruntimeclient.Client, sa *corev1.ServiceAccount, expiration time.Duration) (*authenticationv1.TokenRequest, error) {
	if m.maxLifetime > 0 {
		expiration = min(expiration, m.maxLifetime)
	}
	m.calls++
	m.serviceAccount = ctrlruntimeclient.ObjectKeyFromObject(sa)
	return &authenticationv1.TokenRequest{Status: authenticationv1.TokenRequestStatus{
		Token:               fmt.Sprintf("token-%d", m.calls),
		ExpirationTimestamp: metav1.NewTime(m.now().Add(expiration)),
	}}, nil
}

// kubeconfigFixture is a kubeconfigReconciler over fake clients for the three
// workspaces it works in. The provider workspace is scheduled and has its root CA.
type kubeconfigFixture struct {
	t          *testing.T
	reconciler *kubeconfigReconciler
	user       ctrlruntimeclient.Client // the user's workspace
	providers  ctrlruntimeclient.Client // root:providers
	workspace  ctrlruntimeclient.Client // the provider workspace
	minter     *fakeMinter
	now        time.Time
}

func newKubeconfigFixture(t *testing.T) *kubeconfigFixture {
	t.Helper()
	f := &kubeconfigFixture{
		t:    t,
		user: newFakeClient(t),
		providers: newFakeClient(t, &kcptenancyv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: testWorkspace},
			Spec:       kcptenancyv1alpha1.WorkspaceSpec{Cluster: testProviderLC},
		}),
		workspace: newFakeClient(t, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: rootCAConfigMapName, Namespace: providerSANamespace},
			Data:       map[string]string{"ca.crt": testCA},
		}),
		now: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
	}
	now := func() time.Time { return f.now }
	f.minter = &fakeMinter{now: now}
	f.reconciler = &kubeconfigReconciler{
		kcpAdminClient: fakeKCP{
			DefaultProvidersWorkspace.String(): f.providers,
			testWorkspacePath:                  f.workspace,
		},
		providersWsPath: DefaultProvidersWorkspace,
		frontProxyURL:   testServerURL,
		tokenExpiration: testTokenLifetime,
		mintToken:       f.minter.mint,
		now:             now,
	}
	return f
}

func (f *kubeconfigFixture) reconcile(provider *pmprovidersv1alpha1.Provider) (result, error) {
	f.t.Helper()
	return f.reconciler.reconcile(testContext(), f.user, provider)
}

// issuedProvider returns a Provider whose kubeconfig has been issued once.
func (f *kubeconfigFixture) issuedProvider() *pmprovidersv1alpha1.Provider {
	f.t.Helper()
	provider := newProvider()
	_, err := f.reconcile(provider)
	require.NoError(f.t, err)
	require.Equal(f.t, 1, f.minter.calls)
	return provider
}

func (f *kubeconfigFixture) kubeconfigSecret(name string) *corev1.Secret {
	f.t.Helper()
	secret := &corev1.Secret{}
	require.NoError(f.t, f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Namespace: "default", Name: name}, secret))
	return secret
}

func TestKubeconfigReconcilerWaitsForScheduling(t *testing.T) {
	f := newKubeconfigFixture(t)
	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, f.providers.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: testWorkspace}, ws))
	ws.Spec.Cluster = ""
	require.NoError(t, f.providers.Update(context.Background(), ws))
	provider := newProvider()

	res, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true, requeueAfter: pollInterval}, res)
	assert.Zero(t, f.minter.calls)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigPendingReason)
}

func TestKubeconfigReconcilerWaitsForRootCA(t *testing.T) {
	f := newKubeconfigFixture(t)
	require.NoError(t, f.workspace.Delete(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: rootCAConfigMapName, Namespace: providerSANamespace},
	}))
	provider := newProvider()

	res, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, result{stop: true, requeueAfter: pollInterval}, res)
	assert.Zero(t, f.minter.calls)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigPendingReason)
}

func TestKubeconfigReconcilerIssuesKubeconfig(t *testing.T) {
	f := newKubeconfigFixture(t)
	provider := newProvider()

	res, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, 1, f.minter.calls)
	assert.Equal(t, ctrlruntimeclient.ObjectKey{Namespace: providerSANamespace, Name: testProvider + "-provider"}, f.minter.serviceAccount)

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
	assert.Equal(t, result{requeueAfter: testTokenLifetime * 2 / 3}, res, "renew after two thirds of the lifetime")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderKubeconfigIssuedReason)
}

func TestKubeconfigReconcilerRenewsTokenOnlyWhenDue(t *testing.T) {
	f := newKubeconfigFixture(t)
	provider := f.issuedProvider()

	f.now = f.now.Add(10 * time.Minute)
	res, err := f.reconcile(provider)
	require.NoError(t, err)
	assert.Equal(t, 1, f.minter.calls, "the token is still fresh")
	assert.Equal(t, 30*time.Minute, res.requeueAfter, "requeued for when it is due")

	f.now = f.now.Add(30 * time.Minute)
	_, err = f.reconcile(provider)
	require.NoError(t, err)
	assert.Equal(t, 2, f.minter.calls)
	assert.Equal(t, "token-2", string(f.kubeconfigSecret(testKubeconfigName).Data["token"]))
}

func TestKubeconfigReconcilerKeepsShortenedToken(t *testing.T) {
	f := newKubeconfigFixture(t)
	// A third of the requested lifetime or less used to be renewed on every reconcile.
	f.minter.maxLifetime = testTokenLifetime / 6
	provider := f.issuedProvider()

	res, err := f.reconcile(provider)
	require.NoError(t, err)
	assert.Equal(t, 1, f.minter.calls, "the token is still fresh")
	assert.Equal(t, f.minter.maxLifetime*2/3, res.requeueAfter, "renew after two thirds of the granted lifetime")
}

func TestKubeconfigReconcilerReissuesForNewHost(t *testing.T) {
	f := newKubeconfigFixture(t)
	provider := f.issuedProvider()

	provider.Spec.HostOverride = "https://other.example.com"
	_, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, 2, f.minter.calls)
	kubeconfig, err := clientcmd.Load(f.kubeconfigSecret(testKubeconfigName).Data["kubeconfig"])
	require.NoError(t, err)
	assert.Equal(t, "https://other.example.com/clusters/"+testProviderLC, kubeconfig.Clusters["default-cluster"].Server)
}

func TestKubeconfigReconcilerMovesSecret(t *testing.T) {
	f := newKubeconfigFixture(t)
	provider := f.issuedProvider()

	provider.Spec.ProviderKubeconfigSecret = &pmprovidersv1alpha1.KubeconfigSecretSpec{Name: "moved", Namespace: "default", Key: "token"}
	_, err := f.reconcile(provider)
	require.NoError(t, err)

	err = f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Namespace: "default", Name: testKubeconfigName}, &corev1.Secret{})
	assert.True(t, apierrors.IsNotFound(err), "the old Secret is deleted, got %v", err)
	secret := f.kubeconfigSecret("moved")
	assert.NotEmpty(t, secret.Data["token"], "kubeconfig under the requested key")
	assert.NotEmpty(t, secret.Data["token-file"], "token next to it, under a key that does not collide")
	assert.Equal(t, &corev1.SecretReference{Namespace: "default", Name: "moved"}, provider.Status.ProviderKubeconfigSecretRef)
}

func TestKubeconfigReconcilerFailsToIssueToken(t *testing.T) {
	f := newKubeconfigFixture(t)
	f.reconciler.mintToken = func(context.Context, ctrlruntimeclient.Client, *corev1.ServiceAccount, time.Duration) (*authenticationv1.TokenRequest, error) {
		return nil, errors.New("boom")
	}
	provider := newProvider()

	_, err := f.reconcile(provider)

	assert.ErrorContains(t, err, "boom")
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigFailedReason)
}

func TestKubeconfigReconcilerDeletesSecretOnDeletion(t *testing.T) {
	f := newKubeconfigFixture(t)
	provider := f.issuedProvider()
	provider.DeletionTimestamp = &metav1.Time{Time: f.now}

	res, err := f.reconcile(provider)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	err = f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Namespace: "default", Name: testKubeconfigName}, &corev1.Secret{})
	assert.True(t, apierrors.IsNotFound(err), "the kubeconfig Secret is deleted, got %v", err)
	assert.Nil(t, provider.Status.ProviderKubeconfigSecretRef)
	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason)
}
