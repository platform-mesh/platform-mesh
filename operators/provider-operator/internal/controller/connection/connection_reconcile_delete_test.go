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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// agentStub serves /versions and answers DELETE on the v1 connection
// path with deleteStatus (and an ErrorResponse with deleteReason when
// set). It records the deleted path.
func agentStub(t *testing.T, deleteStatus int, deleteReason string, deletedPath *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newDeleteTestReconciler(srv *httptest.Server) *Reconciler {
	verCache := newVersionCache()
	return &Reconciler{
		httpClient: srv.Client(),
		validate:   &validateReconciler{},
		version:    &versionReconciler{verCache: verCache},
		handshake:  newHandshakeReconciler(nil),
	}
}

// deletingFixture returns a client holding fx's token Secret and its
// Connection marked for deletion, still holding the finalizer.
func deletingFixture(t *testing.T, fx testFixture, withTokenSecret bool) ctrlruntimeclient.Client {
	t.Helper()
	now := metav1.Now()
	fx.conn.DeletionTimestamp = &now
	fx.conn.Finalizers = []string{connectionFinalizer}
	b := fake.NewClientBuilder().
		WithScheme(newTestScheme(t)).
		WithStatusSubresource(&pmprovidersv1alpha1.Connection{}).
		WithObjects(fx.conn)
	if withTokenSecret {
		b = b.WithObjects(fx.secret)
	}
	return b.Build()
}

func getConnection(t *testing.T, cl ctrlruntimeclient.Client, fx testFixture) (*pmprovidersv1alpha1.Connection, bool) {
	t.Helper()
	cur := &pmprovidersv1alpha1.Connection{}
	err := cl.Get(testCtx(t), ctrlruntimeclient.ObjectKeyFromObject(fx.conn), cur)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("get Connection: %v", err)
	}
	return cur, true
}

// TestReconcileDelete: the DELETE is attempted once when possible, and
// the finalizer is released whatever the outcome.
func TestReconcileDelete(t *testing.T) {
	tests := []struct {
		name            string
		deleteStatus    int
		deleteReason    string
		withTokenSecret bool
		wantDialed      bool
	}{
		{name: "server confirms", deleteStatus: http.StatusOK, withTokenSecret: true, wantDialed: true},
		{name: "token rejected", deleteStatus: http.StatusForbidden, deleteReason: agentclientv1.ReasonUnknownToken, withTokenSecret: true, wantDialed: true},
		{name: "provider error", deleteStatus: http.StatusInternalServerError, deleteReason: agentclientv1.ReasonInternalError, withTokenSecret: true, wantDialed: true},
		{name: "non-agent response", deleteStatus: http.StatusBadGateway, withTokenSecret: true, wantDialed: true},
		{name: "no token secret", withTokenSecret: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var deletedPath string
			srv := agentStub(t, tc.deleteStatus, tc.deleteReason, &deletedPath)
			fx := newFixture(t, srv.URL)
			cl := deletingFixture(t, fx, tc.withTokenSecret)
			r := newDeleteTestReconciler(srv)

			conn, _ := getConnection(t, cl, fx)
			res, err := r.reconcileDelete(testCtx(t), cl, conn)
			if err != nil {
				t.Fatalf("reconcileDelete: %v", err)
			}
			if res.RequeueAfter != 0 || res.Requeue {
				t.Errorf("result = %+v, want no retry", res)
			}

			wantPath := ""
			if tc.wantDialed {
				wantPath = agentclient.ConnectionPath(agentclient.V1, string(fx.conn.UID))
			}
			if deletedPath != wantPath {
				t.Errorf("DELETE path = %q, want %q", deletedPath, wantPath)
			}
			if cur, exists := getConnection(t, cl, fx); exists {
				t.Errorf("Connection still present with finalizers %v", cur.Finalizers)
			}
		})
	}

	t.Run("unreachable server", func(t *testing.T) {
		var deletedPath string
		srv := agentStub(t, http.StatusOK, "", &deletedPath)
		fx := newFixture(t, srv.URL)
		cl := deletingFixture(t, fx, true)
		r := newDeleteTestReconciler(srv)
		srv.Close()

		conn, _ := getConnection(t, cl, fx)
		if _, err := r.reconcileDelete(testCtx(t), cl, conn); err != nil {
			t.Fatalf("reconcileDelete: %v", err)
		}
		if cur, exists := getConnection(t, cl, fx); exists {
			t.Errorf("Connection still present with finalizers %v", cur.Finalizers)
		}
	})
}
