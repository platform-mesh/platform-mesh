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

// Package grpctls builds mutual-TLS transport credentials for the schema
// stream between listener and gateway from PEM files that may be rotated
// at runtime (e.g. cert-manager secrets mounted as volumes).
package grpctls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"google.golang.org/grpc/credentials"

	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
)

// Files names the PEM files of one side of the connection: its own
// certificate and key, and the CA that signs the peer's certificate.
type Files struct {
	CertFile string
	KeyFile  string
	CAFile   string
}

// Enabled reports whether any file is configured.
func (f Files) Enabled() bool {
	return f.CertFile != "" || f.KeyFile != "" || f.CAFile != ""
}

// Validate requires either all files or none.
func (f Files) Validate() error {
	if f.Enabled() && (f.CertFile == "" || f.KeyFile == "" || f.CAFile == "") {
		return errors.New("certificate, key and CA file must all be set to enable gRPC TLS")
	}
	return nil
}

// Runnable is started with the process context and keeps the certificate
// up to date (certwatcher.CertWatcher satisfies it).
type Runnable interface {
	Start(ctx context.Context) error
}

// ServerCredentials returns credentials that serve CertFile/KeyFile and
// require a client certificate signed by CAFile. Start the returned
// Runnable to pick up rotated certificates.
func ServerCredentials(f Files) (credentials.TransportCredentials, Runnable, error) {
	cw, err := certwatcher.New(f.CertFile, f.KeyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load gRPC server certificate: %w", err)
	}
	pool, err := newCAPool(f.CAFile)
	if err != nil {
		return nil, nil, err
	}

	base := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		NextProtos:     []string{"h2"},
		ClientAuth:     tls.RequireAndVerifyClientCert,
		GetCertificate: cw.GetCertificate,
	}
	cfg := base.Clone()
	cfg.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
		// Re-read the client CA on every handshake if the file changed.
		roots, err := pool.get()
		if err != nil {
			return nil, err
		}
		perConn := base.Clone()
		perConn.ClientCAs = roots
		return perConn, nil
	}
	return credentials.NewTLS(cfg), cw, nil
}

// ClientCredentials returns credentials that present CertFile/KeyFile and
// verify the server certificate for serverName against CAFile. Start the
// returned Runnable to pick up rotated certificates.
func ClientCredentials(f Files, serverName string) (credentials.TransportCredentials, Runnable, error) {
	if serverName == "" {
		return nil, nil, errors.New("server name is required for gRPC TLS")
	}
	cw, err := certwatcher.New(f.CertFile, f.KeyFile)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load gRPC client certificate: %w", err)
	}
	pool, err := newCAPool(f.CAFile)
	if err != nil {
		return nil, nil, err
	}

	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2"},
		ServerName: serverName,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return cw.GetCertificate(nil)
		},
		// The standard verification only supports a fixed RootCAs pool. The
		// server certificate is verified in VerifyConnection instead, against
		// the CA file as it is at handshake time, so CA rotation works
		// without a restart. See the crypto/tls VerifyConnection example.
		InsecureSkipVerify: true, //nolint:gosec // verified in VerifyConnection
		VerifyConnection: func(cs tls.ConnectionState) error {
			roots, err := pool.get()
			if err != nil {
				return err
			}
			return verifyServer(cs, roots, serverName)
		},
	}
	return credentials.NewTLS(cfg), cw, nil
}

func verifyServer(cs tls.ConnectionState, roots *x509.CertPool, serverName string) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("server presented no certificate")
	}
	intermediates := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		intermediates.AddCert(c)
	}
	_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: intermediates,
		DNSName:       serverName,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	return err
}

// caPool caches a CA bundle and reloads it when the file changes.
type caPool struct {
	file string

	mu      sync.Mutex
	pool    *x509.CertPool
	modTime time.Time
	size    int64
}

func newCAPool(file string) (*caPool, error) {
	p := &caPool{file: file}
	if _, err := p.get(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *caPool) get() (*x509.CertPool, error) {
	info, err := os.Stat(p.file)
	if err != nil {
		return p.cachedOr(fmt.Errorf("failed to stat gRPC CA file: %w", err))
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil && info.ModTime().Equal(p.modTime) && info.Size() == p.size {
		return p.pool, nil
	}
	data, err := os.ReadFile(p.file)
	if err != nil {
		if p.pool != nil {
			return p.pool, nil
		}
		return nil, fmt.Errorf("failed to read gRPC CA file: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		if p.pool != nil {
			// A half-written file during rotation: keep the last good pool.
			return p.pool, nil
		}
		return nil, errors.New("gRPC CA file contains no PEM certificates")
	}
	p.pool, p.modTime, p.size = pool, info.ModTime(), info.Size()
	return pool, nil
}

// cachedOr returns the last good pool, or err if there is none. A rotated
// secret volume briefly swaps symlinks; keep serving meanwhile.
func (p *caPool) cachedOr(err error) (*x509.CertPool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pool != nil {
		return p.pool, nil
	}
	return nil, err
}
