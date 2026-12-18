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

package listener

import (
	"context"
	"crypto/x509"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/credentials"

	"go.platform-mesh.io/kubernetes-graphql-gateway/defaults"
	"go.platform-mesh.io/kubernetes-graphql-gateway/gateway/gateway/watcher"
	"go.platform-mesh.io/kubernetes-graphql-gateway/internal/grpctls"
	"go.platform-mesh.io/kubernetes-graphql-gateway/internal/grpctls/grpctlstest"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/pkg/schemahandler"
)

type recordingHandler struct {
	mu      sync.Mutex
	schemas map[string][]byte
}

func (h *recordingHandler) OnSchemaChanged(_ context.Context, cluster string, schema []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.schemas[cluster] = schema
}

func (h *recordingHandler) OnSchemaDeleted(_ context.Context, cluster string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.schemas, cluster)
}

func (h *recordingHandler) get(cluster string) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.schemas[cluster]
}

// startListenerServer starts the listener's schema stream server on a free
// port and returns its address.
func startListenerServer(t *testing.T, files grpctls.Files) (string, *schemahandler.GRPCHandler) {
	t.Helper()
	handler := schemahandler.NewGRPCHandler()
	srv, _, err := newGRPCServer(defaults.DefaultGRPCMaxMsgSize, files, handler)
	require.NoError(t, err)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String(), handler
}

func runWatcher(t *testing.T, addr string, creds credentials.TransportCredentials) (*recordingHandler, *watcher.StreamState) {
	t.Helper()
	handler := &recordingHandler{schemas: map[string][]byte{}}
	state := &watcher.StreamState{}
	gw, err := watcher.NewGRPCWatcher(watcher.GRPCWatcherConfig{
		Address:              addr,
		MaxRecvMsgSize:       defaults.DefaultGRPCMaxMsgSize,
		TransportCredentials: creds,
	}, handler, state)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = gw.Run(ctx) }()
	return handler, state
}

func TestSchemaStreamOverMutualTLS(t *testing.T) {
	ca := grpctlstest.NewCA(t)
	serverFiles, clientFiles := grpctlstest.Pair(t, ca, t.TempDir(), "localhost")

	// The gateway dials 127.0.0.1 but verifies the certificate for
	// "localhost", as it does for the listener Service's DNS name.
	addr, handler := startListenerServer(t, serverFiles)
	require.NoError(t, handler.Write(t.Context(), []byte(`{"schema":1}`), "root:org"))

	t.Run("gateway with a valid client certificate receives schemas", func(t *testing.T) {
		creds, _, err := grpctls.ClientCredentials(clientFiles, "localhost")
		require.NoError(t, err)
		received, state := runWatcher(t, addr, creds)
		assert.Eventually(t, func() bool { return string(received.get("root:org")) == `{"schema":1}` },
			10*time.Second, 100*time.Millisecond)
		assert.True(t, state.Connected())
	})

	t.Run("plaintext gateway never connects", func(t *testing.T) {
		received, state := runWatcher(t, addr, nil)
		assert.Never(t, func() bool { return state.Connected() || received.get("root:org") != nil },
			2*time.Second, 100*time.Millisecond)
	})

	t.Run("gateway with a foreign client certificate never receives schemas", func(t *testing.T) {
		foreign := grpctlstest.NewCA(t)
		c, k, _ := foreign.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(time.Hour))
		files := grpctlstest.WriteFiles(t, filepath.Join(t.TempDir(), "foreign"), c, k, ca.PEM)
		creds, _, err := grpctls.ClientCredentials(files, "localhost")
		require.NoError(t, err)
		received, state := runWatcher(t, addr, creds)
		assert.Never(t, func() bool { return received.get("root:org") != nil }, 2*time.Second, 100*time.Millisecond)
		assert.Eventually(t, func() bool { return state.Ready(10*time.Minute) != nil }, 5*time.Second, 50*time.Millisecond,
			"a gateway that is rejected must not report ready, even within the disconnect grace period")
	})
}

func TestSchemaStreamWithoutTLS(t *testing.T) {
	addr, handler := startListenerServer(t, grpctls.Files{})
	require.NoError(t, handler.Write(t.Context(), []byte(`{}`), "c"))
	received, _ := runWatcher(t, addr, nil)
	assert.Eventually(t, func() bool { return received.get("c") != nil }, 10*time.Second, 100*time.Millisecond,
		"plaintext keeps working when no TLS files are configured")
}
