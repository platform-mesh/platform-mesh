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

// Package grpctlstest generates certificates for tests of gRPC mutual TLS.
package grpctlstest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/kubernetes-graphql-gateway/internal/grpctls"
)

var serial atomic.Int64

// CA is a test certificate authority.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	PEM  []byte
}

// NewCA creates a self-signed CA valid for one hour.
func NewCA(t testing.TB) *CA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial.Add(1)),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return &CA{cert: cert, key: key, PEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// Issue returns a PEM certificate and key signed by the CA, and its serial.
func (c *CA) Issue(t testing.TB, usage x509.ExtKeyUsage, dnsName string, notAfter time.Time) (certPEM, keyPEM []byte, serialNo int64) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	serialNo = serial.Add(1)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serialNo),
		Subject:      pkix.Name{CommonName: "leaf"},
		NotBefore:    time.Now().Add(-2 * time.Hour),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
	}
	if dnsName != "" {
		tmpl.DNSNames = []string{dnsName}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, &key.PublicKey, c.key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), serialNo
}

// WriteFiles writes tls.crt, tls.key and ca.crt into dir.
func WriteFiles(t testing.TB, dir string, certPEM, keyPEM, caPEM []byte) grpctls.Files {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	f := grpctls.Files{CertFile: filepath.Join(dir, "tls.crt"), KeyFile: filepath.Join(dir, "tls.key"), CAFile: filepath.Join(dir, "ca.crt")}
	require.NoError(t, os.WriteFile(f.CertFile, certPEM, 0o600))
	require.NoError(t, os.WriteFile(f.KeyFile, keyPEM, 0o600))
	require.NoError(t, os.WriteFile(f.CAFile, caPEM, 0o600))
	return f
}

// Pair writes server and client files for a server certificate valid for
// serverName, both signed by ca, into dir/server and dir/client.
func Pair(t testing.TB, ca *CA, dir, serverName string) (server, client grpctls.Files) {
	t.Helper()
	sc, sk, _ := ca.Issue(t, x509.ExtKeyUsageServerAuth, serverName, time.Now().Add(time.Hour))
	cc, ck, _ := ca.Issue(t, x509.ExtKeyUsageClientAuth, "", time.Now().Add(time.Hour))
	return WriteFiles(t, filepath.Join(dir, "server"), sc, sk, ca.PEM), WriteFiles(t, filepath.Join(dir, "client"), cc, ck, ca.PEM)
}
