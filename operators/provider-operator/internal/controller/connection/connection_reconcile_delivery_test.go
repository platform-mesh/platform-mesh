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

package connection

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// newDeliveryReconciler returns a deliveryReconciler that calls baseURL with
// httpClient, has v1 cached for baseURL and reads kcp's root CA from
// rootCAReader.
func newDeliveryReconciler(httpClient *http.Client, baseURL string, rootCAReader ctrlruntimeclient.Reader) *deliveryReconciler {
	versions := newVersionCache()
	versions.set(baseURL, agentclient.V1)
	return &deliveryReconciler{
		httpClient:     httpClient,
		versions:       versions,
		kcpExternalURL: "https://kcp.pm.example",
		apiReader: func(context.Context) (ctrlruntimeclient.Reader, error) {
			return rootCAReader, nil
		},
	}
}

// newRootCAReader returns a reader that holds kcp's root CA, "stub-ca-bundle",
// in the Connection's namespace.
func newRootCAReader(t *testing.T, fx testFixture) ctrlruntimeclient.Reader {
	t.Helper()
	rootCA := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: kubeRootCAConfigMap, Namespace: fx.conn.Namespace},
		Data:       map[string]string{"ca.crt": "stub-ca-bundle"},
	}
	return newFakeClient(t, rootCA)
}

// deliveryClient returns a client holding the Connection, its registration
// token Secret and its SA-token Secret.
func deliveryClient(t *testing.T, fx testFixture) ctrlruntimeclient.Client {
	t.Helper()
	return newFakeClient(t, fx.conn, fx.secret, fx.saTokenSecret)
}

// recordingServer is an agent server that answers every request with handler
// and records the last request's body into *body.
func recordingServer(t *testing.T, body *agentclientv1.HandshakeRequest, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body != nil {
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, body)
		}
		if handler != nil {
			handler(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDeliveryReconcilerDeliversKubeconfig(t *testing.T) {
	var gotBody agentclientv1.HandshakeRequest
	var gotAuth, gotMethod, gotPath, gotRequestID string
	srv := recordingServer(t, &gotBody, func(_ http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotRequestID = r.Header.Get(agentclientv1.RequestIDHeader)
	})
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, newRootCAReader(t, fx))

	res, err := r.reconcile(clusterCtx(t), deliveryClient(t, fx), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{requeueAfter: resyncInterval}, res)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionTrue, pmprovidersv1alpha1.ConnectionHandshakeSucceededReason)
	assert.Equal(t, http.MethodPut, gotMethod)
	assert.Equal(t, agentclient.ConnectionPath(agentclient.V1, string(fx.conn.UID)), gotPath)
	assert.NotEmpty(t, gotRequestID, "%s header", agentclientv1.RequestIDHeader)
	assert.Regexp(t, "^Bearer .+", gotAuth)
	assert.Equal(t, agentclientv1.HandshakeRequest{
		KcpURL:      "https://kcp.pm.example/clusters/test-cluster",
		KcpCABundle: "stub-ca-bundle",
		SAToken:     "stub-sa-token",
	}, gotBody)
}

func TestDeliveryReconcilerUsesLogicalClusterName(t *testing.T) {
	var gotBody agentclientv1.HandshakeRequest
	srv := recordingServer(t, &gotBody, nil)
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, newRootCAReader(t, fx))

	_, err := r.reconcile(clusterCtxNamed(t, "connections#2abc3def"), deliveryClient(t, fx), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, "https://kcp.pm.example/clusters/2abc3def", gotBody.KcpURL, "the cluster name without the multi-provider prefix")
}

func TestDeliveryReconcilerMapsRejections(t *testing.T) {
	tests := []struct {
		serverReason string
		code         int
		wantReason   string
		wantRetry    time.Duration
	}{
		{agentclientv1.ReasonUnknownToken, http.StatusForbidden, pmprovidersv1alpha1.ConnectionRegistrationTokenRejectedReason, retryRejected},
		{agentclientv1.ReasonInvalidCredential, http.StatusForbidden, pmprovidersv1alpha1.ConnectionRegistrationTokenRejectedReason, retryRejected},
		{agentclientv1.ReasonCredentialExpired, http.StatusForbidden, pmprovidersv1alpha1.ConnectionHandshakeRejectedReason, retryOther},
		{agentclientv1.ReasonInternalError, http.StatusInternalServerError, pmprovidersv1alpha1.ConnectionHandshakeRejectedReason, retryOther},
	}
	for _, tc := range tests {
		t.Run(tc.serverReason, func(t *testing.T) {
			var gotRequestID string
			srv := recordingServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
				gotRequestID = r.Header.Get(agentclientv1.RequestIDHeader)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_ = json.NewEncoder(w).Encode(agentclientv1.ErrorResponse{Reason: tc.serverReason, Message: "server says why", RequestID: gotRequestID})
			})
			fx := newFixture(t, srv.URL)
			r := newDeliveryReconciler(srv.Client(), srv.URL, newRootCAReader(t, fx))

			res, err := r.reconcile(clusterCtx(t), deliveryClient(t, fx), fx.conn)
			require.NoError(t, err)

			assert.Equal(t, result{requeueAfter: tc.wantRetry}, res)
			_, cached := r.versions.get(srv.URL)
			assert.True(t, cached, "the version is kept for an answer from the agent server")
			c := requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, tc.wantReason)
			for _, want := range []string{tc.serverReason, "server says why", gotRequestID} {
				assert.Contains(t, c.Message, want)
			}
		})
	}
}

func TestDeliveryReconcilerForgetsVersionWhenServerIsUnreachable(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close()
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(http.DefaultClient, srv.URL, newRootCAReader(t, fx))

	res, err := r.reconcile(clusterCtx(t), deliveryClient(t, fx), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{requeueAfter: retryUnreachable}, res)
	_, cached := r.versions.get(srv.URL)
	assert.False(t, cached)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionServerUnreachableReason)
}

func TestDeliveryReconcilerReportsNonAgentResponseAsUnreachable(t *testing.T) {
	srv := recordingServer(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, newRootCAReader(t, fx))

	res, err := r.reconcile(clusterCtx(t), deliveryClient(t, fx), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{requeueAfter: retryUnreachable}, res)
	_, cached := r.versions.get(srv.URL)
	assert.False(t, cached)
	c := requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionServerUnreachableReason)
	assert.Contains(t, c.Message, "without a remote providers agent response")
}

func TestDeliveryReconcilerPrefersCABundlePath(t *testing.T) {
	var gotBody agentclientv1.HandshakeRequest
	srv := recordingServer(t, &gotBody, nil)
	path := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(path, []byte("file-ca-bundle"), 0o600))
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, newRootCAReader(t, fx))
	r.kcpCABundlePath = path

	_, err := r.reconcile(clusterCtx(t), deliveryClient(t, fx), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, "file-ca-bundle", gotBody.KcpCABundle)
}

func TestDeliveryReconcilerWaitsForRootCA(t *testing.T) {
	srv := recordingServer(t, nil, func(http.ResponseWriter, *http.Request) {
		t.Error("delivered without kcp's root CA")
	})
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, newFakeClient(t))

	res, err := r.reconcile(clusterCtx(t), deliveryClient(t, fx), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{requeueAfter: retryOther}, res)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionKCPCAPendingReason)
}

func TestDeliveryReconcilerFailsWithoutUsableTokens(t *testing.T) {
	srv := recordingServer(t, nil, func(http.ResponseWriter, *http.Request) {
		t.Error("delivered without usable tokens")
	})
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, newRootCAReader(t, fx))

	_, err := r.reconcile(clusterCtx(t), newFakeClient(t, fx.conn, fx.saTokenSecret), fx.conn)
	assert.ErrorContains(t, err, "registration token is not usable")

	_, err = r.reconcile(clusterCtx(t), newFakeClient(t, fx.conn, fx.secret), fx.conn)
	assert.ErrorContains(t, err, "has no token")
}

func TestVersionUsesCache(t *testing.T) {
	probed := false
	srv := recordingServer(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		probed = true
		w.WriteHeader(http.StatusTeapot)
	})
	fx := newFixture(t, srv.URL)
	r := newDeliveryReconciler(srv.Client(), srv.URL, nil)

	version, _, ok := r.version(testCtx(t), fx.conn)

	assert.True(t, ok)
	assert.Equal(t, agentclient.V1, version)
	assert.False(t, probed, "/versions must not be read on a cache hit")
}

func TestVersionReadsAndCachesVersion(t *testing.T) {
	srv := recordingServer(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(agentclient.VersionsResponse{Versions: []string{agentclient.V1}})
	})
	fx := newFixture(t, srv.URL)
	r := &deliveryReconciler{httpClient: srv.Client(), versions: newVersionCache()}

	version, _, ok := r.version(testCtx(t), fx.conn)

	assert.True(t, ok)
	assert.Equal(t, agentclient.V1, version)
	cached, hit := r.versions.get(srv.URL)
	assert.True(t, hit)
	assert.Equal(t, agentclient.V1, cached)
}

func TestVersionReportsFailedProbe(t *testing.T) {
	srv := recordingServer(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("internal-response-body"))
	})
	fx := newFixture(t, srv.URL)
	r := &deliveryReconciler{httpClient: srv.Client(), versions: newVersionCache()}

	_, res, ok := r.version(testCtx(t), fx.conn)

	assert.False(t, ok)
	assert.Equal(t, result{requeueAfter: retryUnreachable}, res)
	c := requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionServerUnreachableReason)
	assert.NotContains(t, c.Message, "internal-response-body")
}

func TestVersionReportsNoCommonVersion(t *testing.T) {
	srv := recordingServer(t, nil, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(agentclient.VersionsResponse{Versions: []string{"v999"}})
	})
	fx := newFixture(t, srv.URL)
	r := &deliveryReconciler{httpClient: srv.Client(), versions: newVersionCache()}

	_, res, ok := r.version(testCtx(t), fx.conn)

	assert.False(t, ok)
	assert.Equal(t, result{requeueAfter: retryRejected}, res)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionUnsupportedProtocolVersionReason)
}

func TestVersionCacheInvalidate(t *testing.T) {
	c := newVersionCache()
	c.set("u", agentclient.V1)
	_, hit := c.get("u")
	require.True(t, hit)

	c.invalidate("u")
	_, hit = c.get("u")
	assert.False(t, hit)
}

// agentStub serves /versions and answers DELETE on the v1 connection
// path with deleteStatus (and an ErrorResponse with deleteReason when
// set). It records the deleted path.
func agentStub(t *testing.T, deleteStatus int, deleteReason string, deletedPath *string) *httptest.Server {
	t.Helper()
	return recordingServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == agentclient.VersionsPath {
			_ = json.NewEncoder(w).Encode(agentclient.VersionsResponse{Versions: []string{agentclient.V1}})
			return
		}
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		*deletedPath = r.URL.Path
		if deleteReason != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(deleteStatus)
			_ = json.NewEncoder(w).Encode(agentclientv1.ErrorResponse{Reason: deleteReason, Message: "m"})
			return
		}
		w.WriteHeader(deleteStatus)
	})
}

// TestDeliveryReconcilerDeletesOnDeletion: the DELETE is attempted once when
// possible, and the sequence goes on whatever the outcome.
func TestDeliveryReconcilerDeletesOnDeletion(t *testing.T) {
	tests := []struct {
		name            string
		deleteStatus    int
		deleteReason    string
		withTokenSecret bool
		unreachable     bool
		finalizerGone   bool
		wantDialed      bool
	}{
		{name: "server confirms", deleteStatus: http.StatusOK, withTokenSecret: true, wantDialed: true},
		{name: "token rejected", deleteStatus: http.StatusForbidden, deleteReason: agentclientv1.ReasonUnknownToken, withTokenSecret: true, wantDialed: true},
		{name: "provider error", deleteStatus: http.StatusInternalServerError, deleteReason: agentclientv1.ReasonInternalError, withTokenSecret: true, wantDialed: true},
		{name: "non-agent response", deleteStatus: http.StatusBadGateway, withTokenSecret: true, wantDialed: true},
		{name: "no token secret", withTokenSecret: false},
		{name: "unreachable server", deleteStatus: http.StatusOK, withTokenSecret: true, unreachable: true},
		{name: "finalizer already removed", deleteStatus: http.StatusOK, withTokenSecret: true, finalizerGone: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var deletedPath string
			srv := agentStub(t, tc.deleteStatus, tc.deleteReason, &deletedPath)
			fx := newFixture(t, srv.URL)
			fx.conn.DeletionTimestamp = &metav1.Time{Time: time.Now()}
			fx.conn.Finalizers = []string{finalizer}
			if tc.finalizerGone {
				// Another finalizer keeps the Connection after ours is removed.
				fx.conn.Finalizers = []string{"other"}
			}
			objs := []ctrlruntimeclient.Object{fx.conn}
			if tc.withTokenSecret {
				objs = append(objs, fx.secret)
			}
			r := &deliveryReconciler{httpClient: srv.Client(), versions: newVersionCache()}
			if tc.unreachable {
				srv.Close()
			}

			res, err := r.reconcile(clusterCtx(t), newFakeClient(t, objs...), fx.conn)
			require.NoError(t, err)

			assert.Equal(t, result{}, res)
			wantPath := ""
			if tc.wantDialed {
				wantPath = agentclient.ConnectionPath(agentclient.V1, string(fx.conn.UID))
			}
			assert.Equal(t, wantPath, deletedPath)
		})
	}
}
