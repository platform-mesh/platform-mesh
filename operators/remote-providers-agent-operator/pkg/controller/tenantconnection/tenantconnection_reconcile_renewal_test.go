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

package tenantconnection

import (
	"context"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testTTL       = time.Hour
	testThreshold = 12 * time.Minute // testTTL * 0.2
)

// fakeMinter issues the token it is given and records what it was asked for.
// The fake client does not serve the TokenRequest subresource, and the
// production minter talks to kcp with the kubeconfig.
type fakeMinter struct {
	token string
	err   error

	calls          int
	serviceAccount string
	ttl            time.Duration
}

func (m *fakeMinter) mint(_ context.Context, _ *clientcmdapi.Config, saNamespace, saName string, ttl time.Duration, _ bool) (string, error) {
	m.calls++
	m.serviceAccount = saNamespace + "/" + saName
	m.ttl = ttl
	return m.token, m.err
}

func newRenewalReconciler(cl ctrlruntimeclient.Client, m *fakeMinter) *renewalReconciler {
	return &renewalReconciler{
		client:                   cl,
		ttl:                      testTTL,
		renewalThresholdFraction: 0.2,
		mintSAToken:              m.mint,
	}
}

// assertRenewed checks the Renewed condition's status and reason, and returns it.
func assertRenewed(t *testing.T, tenantConn *remotev1alpha1.TenantConnection, status metav1.ConditionStatus, reason string) *metav1.Condition {
	t.Helper()
	cond := apimeta.FindStatusCondition(tenantConn.Status.Conditions, remotev1alpha1.TenantConnectionRenewed)
	require.NotNil(t, cond, "Renewed condition")
	assert.Equal(t, status, cond.Status)
	assert.Equal(t, reason, cond.Reason)
	return cond
}

func TestRenewalReconcilerDoesNothingOnDeletion(t *testing.T) {
	tenantConn := newTenantConnection()
	markDeleted(tenantConn)
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Minute)))
	m := &fakeMinter{}

	res, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	assert.Empty(t, tenantConn.Status.Phase)
	assert.Zero(t, m.calls)
}

func TestRenewalReconcilerMarksExpiredTokenRevoked(t *testing.T) {
	tenantConn := newTenantConnection()
	tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseActive
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(-time.Hour)))
	m := &fakeMinter{}

	res, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, result{}, res, "a Revoked TenantConnection waits for PM's next delivery")
	assert.Equal(t, remotev1alpha1.TenantConnectionPhaseRevoked, tenantConn.Status.Phase)
	assert.Zero(t, m.calls, "an expired token cannot be renewed")
	assertRenewed(t, tenantConn, metav1.ConditionFalse, remotev1alpha1.TenantConnectionTokenExpiredReason)
}

func TestRenewalReconcilerRequeuesFreshToken(t *testing.T) {
	tenantConn := newTenantConnection()
	tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseRevoked
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Hour)))
	m := &fakeMinter{}

	res, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, remotev1alpha1.TenantConnectionPhaseActive, tenantConn.Status.Phase)
	assertRenewed(t, tenantConn, metav1.ConditionTrue, remotev1alpha1.TenantConnectionTokenValidReason)
	assert.Zero(t, m.calls)
	assert.False(t, res.stop)
	assert.InDelta(t, (time.Hour - testThreshold).Seconds(), res.requeueAfter.Seconds(), 5,
		"requeue when the token enters the renewal threshold")
}

func TestRenewalReconcilerRenewsTokenNearExpiry(t *testing.T) {
	tenantConn := newTenantConnection()
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(5*time.Minute)))
	cl := newFakeClient(t, secret)
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), secret))
	newExp := time.Now().Add(testTTL)
	m := &fakeMinter{token: saJWT(t, testSANamespace, testSAName, newExp)}

	res, err := newRenewalReconciler(cl, m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, 1, m.calls)
	assert.Equal(t, testSANamespace+"/"+testSAName, m.serviceAccount)
	assert.Equal(t, testTTL, m.ttl)

	got := &corev1.Secret{}
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), got))
	assert.Equal(t, m.token, tokenInSecret(t, got), "the renewed token is written into the kubeconfig Secret")

	assert.Equal(t, remotev1alpha1.TenantConnectionPhaseActive, tenantConn.Status.Phase)
	require.NotNil(t, tenantConn.Status.LastRefreshed)
	assertRenewed(t, tenantConn, metav1.ConditionTrue, remotev1alpha1.TenantConnectionTokenValidReason)
	assert.InDelta(t, (testTTL - testThreshold).Seconds(), res.requeueAfter.Seconds(), 5)
}

func TestRenewalReconcilerRenewsTokenWithoutExp(t *testing.T) {
	tenantConn := newTenantConnection()
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Time{}))
	cl := newFakeClient(t, secret)
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), secret))
	newExp := time.Now().Add(testTTL)
	m := &fakeMinter{token: saJWT(t, testSANamespace, testSAName, newExp)}

	_, err := newRenewalReconciler(cl, m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, 1, m.calls, "a token without exp is renewed into one with exp")
	assert.Equal(t, remotev1alpha1.TenantConnectionPhaseActive, tenantConn.Status.Phase)
}

func TestRenewalReconcilerKeepsSecretWhenMintFails(t *testing.T) {
	tenantConn := newTenantConnection()
	oldToken := saJWT(t, testSANamespace, testSAName, time.Now().Add(5*time.Minute))
	secret := newKubeconfigSecret(t, oldToken)
	cl := newFakeClient(t, secret)
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), secret))
	m := &fakeMinter{err: errors.New("forbidden")}

	_, err := newRenewalReconciler(cl, m).reconcile(context.Background(), tenantConn, secret)
	require.Error(t, err)

	got := &corev1.Secret{}
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), got))
	assert.Equal(t, oldToken, tokenInSecret(t, got))
	assert.Equal(t, remotev1alpha1.TenantConnectionPhaseActive, tenantConn.Status.Phase,
		"the token is still valid, so the TenantConnection is Active")
	assert.Nil(t, tenantConn.Status.LastRefreshed)
	cond := assertRenewed(t, tenantConn, metav1.ConditionFalse, remotev1alpha1.TenantConnectionRenewalFailedReason)
	assert.Contains(t, cond.Message, "forbidden")
}

func TestRenewalReconcilerFailsOnNonServiceAccountToken(t *testing.T) {
	tenantConn := newTenantConnection()
	secret := newKubeconfigSecret(t, "not-a-jwt")
	m := &fakeMinter{}

	_, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), tenantConn, secret)
	require.Error(t, err)
	assert.Zero(t, m.calls)
}

// kcp may grant a shorter lifetime than requested. The renewal is then due
// after the same fraction of that lifetime, not of the requested ttl.
func TestRenewalReconcilerRequeuesShortLivedRenewedToken(t *testing.T) {
	tenantConn := newTenantConnection()
	secret := newKubeconfigSecret(t, saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Minute)))
	cl := newFakeClient(t, secret)
	require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), secret))
	now := time.Now()
	m := &fakeMinter{token: saJWTIssuedAt(t, testSANamespace, testSAName, now, now.Add(10*time.Minute))}

	res, err := newRenewalReconciler(cl, m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Equal(t, 1, m.calls)
	assert.InDelta(t, (8 * time.Minute).Seconds(), res.requeueAfter.Seconds(), 5,
		"renew when a fifth of the granted 10 minutes is left")
}

func TestRenewalReconcilerDoesNotRenewShortLivedTokenEarly(t *testing.T) {
	tenantConn := newTenantConnection()
	now := time.Now()
	secret := newKubeconfigSecret(t, saJWTIssuedAt(t, testSANamespace, testSAName, now.Add(-time.Minute), now.Add(9*time.Minute)))
	m := &fakeMinter{}

	res, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), tenantConn, secret)
	require.NoError(t, err)

	assert.Zero(t, m.calls, "7 of 9 minutes are left before the token's own threshold")
	assert.InDelta(t, (7 * time.Minute).Seconds(), res.requeueAfter.Seconds(), 5)
}

// Claims are unverified: whatever they say, the step neither spins nor
// sleeps past ttl.
func TestRenewalReconcilerBoundsRequeue(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name string
		iat  time.Time
		exp  time.Time
		want time.Duration
	}{
		{name: "lifetime of seconds", iat: now, exp: now.Add(10 * time.Second), want: minRenewalRequeue},
		{name: "exp a year ahead", iat: now, exp: now.Add(365 * 24 * time.Hour), want: testTTL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			secret := newKubeconfigSecret(t, saJWTIssuedAt(t, testSANamespace, testSAName, tc.iat, tc.exp))
			m := &fakeMinter{}

			res, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), newTenantConnection(), secret)
			require.NoError(t, err)

			assert.Zero(t, m.calls)
			assert.Equal(t, tc.want, res.requeueAfter)
		})
	}
}

func TestRenewalReconcilerRejectsUnusableRenewedToken(t *testing.T) {
	tests := []struct {
		name  string
		token func(t *testing.T) string
	}{
		{name: "invalid ServiceAccount name", token: func(t *testing.T) string {
			return saJWT(t, testSANamespace, "../escape", time.Now().Add(testTTL))
		}},
		{name: "no exp", token: func(t *testing.T) string {
			return saJWT(t, testSANamespace, testSAName, time.Time{})
		}},
		{name: "already expired", token: func(t *testing.T) string {
			return saJWT(t, testSANamespace, testSAName, time.Now().Add(-time.Minute))
		}},
		{name: "not a JWT", token: func(*testing.T) string { return "garbage" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			oldToken := saJWT(t, testSANamespace, testSAName, time.Now().Add(time.Minute))
			secret := newKubeconfigSecret(t, oldToken)
			cl := newFakeClient(t, secret)
			require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), secret))
			tenantConn := newTenantConnection()
			m := &fakeMinter{token: tc.token(t)}

			_, err := newRenewalReconciler(cl, m).reconcile(context.Background(), tenantConn, secret)
			require.Error(t, err)

			got := &corev1.Secret{}
			require.NoError(t, cl.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(secret), got))
			assert.Equal(t, oldToken, tokenInSecret(t, got), "an unusable token is not written")
			assert.Nil(t, tenantConn.Status.LastRefreshed)
			assertRenewed(t, tenantConn, metav1.ConditionFalse, remotev1alpha1.TenantConnectionRenewalFailedReason)
		})
	}
}

func TestRenewalReconcilerRejectsInvalidServiceAccountNames(t *testing.T) {
	for _, sub := range []struct{ namespace, name string }{
		{namespace: "Not_A_Namespace", name: testSAName},
		{namespace: testSANamespace, name: "../escape"},
		{namespace: "", name: testSAName},
	} {
		t.Run(sub.namespace+"/"+sub.name, func(t *testing.T) {
			secret := newKubeconfigSecret(t, saJWT(t, sub.namespace, sub.name, time.Now().Add(time.Minute)))
			m := &fakeMinter{}

			_, err := newRenewalReconciler(newFakeClient(t), m).reconcile(context.Background(), newTenantConnection(), secret)
			require.Error(t, err)
			assert.Zero(t, m.calls, "no TokenRequest for an invalid ServiceAccount")
		})
	}
}

// tokenRequestHandler answers a TokenRequest for the test ServiceAccount with
// the token "renewed".
func tokenRequestHandler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/clusters/x/api/v1/namespaces/"+testSANamespace+"/serviceaccounts/"+testSAName+"/token", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"TokenRequest","apiVersion":"authentication.k8s.io/v1","status":{"token":"renewed"}}`))
	})
}

// kubeconfigFor returns a kubeconfig for the logical cluster x on srv.
func kubeconfigFor(srv *httptest.Server) *clientcmdapi.Config {
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters["kcp"] = &clientcmdapi.Cluster{
		Server:                   srv.URL + "/clusters/x",
		CertificateAuthorityData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}),
	}
	kubeconfig.AuthInfos["sa"] = &clientcmdapi.AuthInfo{Token: "current"}
	kubeconfig.Contexts["kcp"] = &clientcmdapi.Context{Cluster: "kcp", AuthInfo: "sa"}
	kubeconfig.CurrentContext = "kcp"
	return kubeconfig
}

func TestMintSATokenRefusesPrivateAddresses(t *testing.T) {
	srv := httptest.NewTLSServer(tokenRequestHandler(t))
	defer srv.Close()
	kubeconfig := kubeconfigFor(srv)

	_, err := mintSAToken(context.Background(), kubeconfig, testSANamespace, testSAName, testTTL, false)
	require.ErrorContains(t, err, "refusing to connect to non-public address 127.0.0.1")

	token, err := mintSAToken(context.Background(), kubeconfig, testSANamespace, testSAName, testTTL, true)
	require.NoError(t, err)
	assert.Equal(t, "renewed", token)
}

func TestMintSATokenClosesItsConnection(t *testing.T) {
	var open atomic.Int32
	srv := httptest.NewUnstartedServer(tokenRequestHandler(t))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	_, err := mintSAToken(context.Background(), kubeconfigFor(srv), testSANamespace, testSAName, testTTL, true)
	require.NoError(t, err)
	assert.Eventually(t, func() bool { return open.Load() == 0 }, 5*time.Second, 10*time.Millisecond,
		"the connection should be closed, not left idle")
}
