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

package grpctls_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"go.platform-mesh.io/kubernetes-graphql-gateway/internal/grpctls"
	"go.platform-mesh.io/kubernetes-graphql-gateway/internal/grpctls/grpctlstest"
)

const serverName = "listener.ns.svc"

func startServer(t *testing.T, creds credentials.TransportCredentials) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(creds))
	healthpb.RegisterHealthServer(srv, health.NewServer())
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

func call(t *testing.T, addr string, creds credentials.TransportCredentials) error {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
	require.NoError(t, err)
	defer conn.Close() //nolint:errcheck
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	return err
}

func clientCreds(t *testing.T, f grpctls.Files, name string) credentials.TransportCredentials {
	t.Helper()
	creds, _, err := grpctls.ClientCredentials(f, name)
	require.NoError(t, err)
	return creds
}

func TestFilesValidate(t *testing.T) {
	assert.NoError(t, grpctls.Files{}.Validate())
	assert.NoError(t, grpctls.Files{CertFile: "a", KeyFile: "b", CAFile: "c"}.Validate())
	assert.Error(t, grpctls.Files{CertFile: "a", KeyFile: "b"}.Validate())
	assert.False(t, grpctls.Files{}.Enabled())
}

func TestMutualTLS(t *testing.T) {
	trusted, foreign := grpctlstest.NewCA(t), grpctlstest.NewCA(t)
	dir := t.TempDir()

	srvCert, srvKey, _ := trusted.Issue(t, x509.ExtKeyUsageServerAuth, serverName, time.Now().Add(time.Hour))
	serverCreds, _, err := grpctls.ServerCredentials(grpctlstest.WriteFiles(t, filepath.Join(dir, "server"), srvCert, srvKey, trusted.PEM))
	require.NoError(t, err)
	addr := startServer(t, serverCreds)

	cliCert, cliKey, _ := trusted.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(time.Hour))
	good := grpctlstest.WriteFiles(t, filepath.Join(dir, "client"), cliCert, cliKey, trusted.PEM)

	t.Run("valid client certificate", func(t *testing.T) {
		assert.NoError(t, call(t, addr, clientCreds(t, good, serverName)))
	})

	t.Run("plaintext client is rejected", func(t *testing.T) {
		assert.Error(t, call(t, addr, insecure.NewCredentials()))
	})

	t.Run("client without certificate is rejected", func(t *testing.T) {
		noCert := credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: serverName,
			RootCAs: func() *x509.CertPool {
				p := x509.NewCertPool()
				p.AppendCertsFromPEM(trusted.PEM)
				return p
			}(),
		})
		assert.Error(t, call(t, addr, noCert))
	})

	t.Run("client certificate from a foreign CA is rejected", func(t *testing.T) {
		c, k, _ := foreign.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(time.Hour))
		f := grpctlstest.WriteFiles(t, filepath.Join(dir, "foreign-client"), c, k, trusted.PEM)
		assert.Error(t, call(t, addr, clientCreds(t, f, serverName)))
	})

	t.Run("expired client certificate is rejected", func(t *testing.T) {
		c, k, _ := trusted.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(-time.Hour))
		f := grpctlstest.WriteFiles(t, filepath.Join(dir, "expired-client"), c, k, trusted.PEM)
		assert.Error(t, call(t, addr, clientCreds(t, f, serverName)))
	})

	t.Run("wrong server name is rejected by the client", func(t *testing.T) {
		assert.Error(t, call(t, addr, clientCreds(t, good, "other.ns.svc")))
	})

	t.Run("server from a foreign CA is rejected by the client", func(t *testing.T) {
		f := grpctlstest.WriteFiles(t, filepath.Join(dir, "client-trusting-foreign"), cliCert, cliKey, foreign.PEM)
		assert.Error(t, call(t, addr, clientCreds(t, f, serverName)))
	})
}

func TestClientCARotation(t *testing.T) {
	oldCA, newCA := grpctlstest.NewCA(t), grpctlstest.NewCA(t)
	dir := t.TempDir()

	srvCert, srvKey, _ := oldCA.Issue(t, x509.ExtKeyUsageServerAuth, serverName, time.Now().Add(time.Hour))
	serverFiles := grpctlstest.WriteFiles(t, filepath.Join(dir, "server"), srvCert, srvKey, oldCA.PEM)
	serverCreds, _, err := grpctls.ServerCredentials(serverFiles)
	require.NoError(t, err)
	addr := startServer(t, serverCreds)

	// A client certificate from the new CA is only accepted once the
	// server's CA file contains the new CA, without a restart.
	cliCert, cliKey, _ := newCA.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(time.Hour))
	client := grpctlstest.WriteFiles(t, filepath.Join(dir, "client"), cliCert, cliKey, oldCA.PEM)
	require.Error(t, call(t, addr, clientCreds(t, client, serverName)))

	bundle := append(append([]byte{}, oldCA.PEM...), newCA.PEM...)
	require.NoError(t, os.WriteFile(serverFiles.CAFile, bundle, 0o600))
	assert.NoError(t, call(t, addr, clientCreds(t, client, serverName)))
}

func TestServerCertificateRotation(t *testing.T) {
	authority := grpctlstest.NewCA(t)
	dir := t.TempDir()

	srvCert, srvKey, firstSerial := authority.Issue(t, x509.ExtKeyUsageServerAuth, serverName, time.Now().Add(time.Hour))
	serverFiles := grpctlstest.WriteFiles(t, filepath.Join(dir, "server"), srvCert, srvKey, authority.PEM)
	serverCreds, watcher, err := grpctls.ServerCredentials(serverFiles)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = watcher.Start(ctx) }()
	addr := startServer(t, serverCreds)

	cliCert, cliKey, _ := authority.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(time.Hour))
	client := grpctlstest.WriteFiles(t, filepath.Join(dir, "client"), cliCert, cliKey, authority.PEM)

	servedSerial := func() int64 {
		var got int64
		creds := clientCreds(t, client, serverName)
		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(&serialRecorder{TransportCredentials: creds, serial: &got}))
		require.NoError(t, err)
		defer conn.Close() //nolint:errcheck
		cctx, ccancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer ccancel()
		_, err = healthpb.NewHealthClient(conn).Check(cctx, &healthpb.HealthCheckRequest{})
		require.NoError(t, err)
		return got
	}
	require.Equal(t, firstSerial, servedSerial())

	newCert, newKey, secondSerial := authority.Issue(t, x509.ExtKeyUsageServerAuth, serverName, time.Now().Add(time.Hour))
	require.NoError(t, os.WriteFile(serverFiles.KeyFile, newKey, 0o600))
	require.NoError(t, os.WriteFile(serverFiles.CertFile, newCert, 0o600))
	assert.Eventually(t, func() bool { return servedSerial() == secondSerial }, 20*time.Second, 200*time.Millisecond,
		"new connections must get the rotated server certificate")
}

// serialRecorder records the serial number of the server certificate.
type serialRecorder struct {
	credentials.TransportCredentials
	serial *int64
}

func (r *serialRecorder) ClientHandshake(ctx context.Context, authority string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	c, info, err := r.TransportCredentials.ClientHandshake(ctx, authority, conn)
	if err == nil {
		if ti, ok := info.(credentials.TLSInfo); ok && len(ti.State.PeerCertificates) > 0 {
			*r.serial = ti.State.PeerCertificates[0].SerialNumber.Int64()
		}
	}
	return c, info, err
}
