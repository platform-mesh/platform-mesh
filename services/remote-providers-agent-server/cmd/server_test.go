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

package cmd

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
)

type syncedCache struct{}

func (syncedCache) WaitForCacheSync(context.Context) bool { return true }

func TestConnectHTTPRunnableHTTP2(t *testing.T) {
	certFile, keyFile := writeCert(t, t.TempDir(), 1)
	certWatcher, err := certwatcher.New(certFile, keyFile)
	if err != nil {
		t.Fatalf("certwatcher: %v", err)
	}

	for _, tc := range []struct {
		name        string
		enableHTTP2 bool
	}{
		{"disabled", false},
		{"enabled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := startRunnable(t, certWatcher.GetCertificate, tc.enableHTTP2)

			// A client that offers only h2.
			conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}}) //nolint:gosec
			negotiated := ""
			if err == nil {
				negotiated = conn.ConnectionState().NegotiatedProtocol
				_ = conn.Close()
			}
			if tc.enableHTTP2 && negotiated != "h2" {
				t.Errorf("negotiated %q (err %v), want h2", negotiated, err)
			}
			if !tc.enableHTTP2 && negotiated == "h2" {
				t.Errorf("negotiated h2 with HTTP/2 disabled")
			}
		})
	}
}

func TestConnectHTTPRunnableReloadsCertificate(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := writeCert(t, dir, 1)
	certWatcher, err := certwatcher.New(certFile, keyFile)
	if err != nil {
		t.Fatalf("certwatcher: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = certWatcher.Start(ctx) }()
	addr := startRunnable(t, certWatcher.GetCertificate, false)

	if serial := servedSerial(t, addr); serial != 1 {
		t.Fatalf("serving certificate %d, want 1", serial)
	}
	writeCert(t, dir, 2)
	deadline := time.Now().Add(10 * time.Second)
	for servedSerial(t, addr) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("still serving the old certificate after it was replaced")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestConnectHTTPRunnableReadyOnceListening(t *testing.T) {
	r := &connectHTTPRunnable{
		listen:  "127.0.0.1:0",
		handler: http.NotFoundHandler(),
		cache:   syncedCache{},
	}
	if err := r.readyz(nil); err == nil {
		t.Fatal("ready before Start")
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- r.Start(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for r.readyz(nil) != nil {
		if time.Now().After(deadline) {
			t.Fatal("not ready after Start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Errorf("Start: %v", err)
	}
}

// startRunnable starts a connectHTTPRunnable on a free local port and returns
// its address. It is stopped when the test ends.
func startRunnable(t *testing.T, getCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error), enableHTTP2 bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithCancel(context.Background())
	r := &connectHTTPRunnable{
		listen:         addr,
		getCertificate: getCertificate,
		enableHTTP2:    enableHTTP2,
		handler:        http.NotFoundHandler(),
		cache:          syncedCache{},
	}
	errCh := make(chan error, 1)
	go func() { errCh <- r.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-errCh; err != nil {
			t.Errorf("Start: %v", err)
		}
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.Dial("tcp", addr)
		if err == nil {
			_ = conn.Close()
			return addr
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not listen on %s: %v", addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func servedSerial(t *testing.T, addr string) int64 {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec
	if err != nil {
		t.Fatalf("TLS dial: %v", err)
	}
	defer conn.Close() //nolint:errcheck
	return conn.ConnectionState().PeerCertificates[0].SerialNumber.Int64()
}

// writeCert writes a self-signed certificate for 127.0.0.1 with the given
// serial number to tls.crt and tls.key in dir.
func writeCert(t *testing.T, dir string, serial int64) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certFile = filepath.Join(dir, "tls.crt")
	keyFile = filepath.Join(dir, "tls.key")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	return certFile, keyFile
}

func TestPathPrefixFrom(t *testing.T) {
	for flag, want := range map[string]string{
		"":                "",
		"/":               "",
		"/platform-mesh":  "/platform-mesh",
		"/platform-mesh/": "/platform-mesh",
	} {
		got, err := pathPrefixFrom(flag)
		if err != nil || got != want {
			t.Errorf("pathPrefixFrom(%q) = %q, %v; want %q", flag, got, err, want)
		}
	}
	if _, err := pathPrefixFrom("platform-mesh"); err == nil {
		t.Error("pathPrefixFrom accepted a prefix without a leading /")
	}
}
