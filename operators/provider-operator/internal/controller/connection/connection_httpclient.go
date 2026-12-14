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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// httpTimeout is the request timeout per delivery attempt.
const httpTimeout = 30 * time.Second

// newHTTPClient returns the client for calls to remote providers agent
// servers. It trusts the system CAs and every PEM-encoded CA bundle in
// caDir, if set. Files that are not PEM certificates, such as a mounted
// ConfigMap's ..data entries, are skipped.
//
// Any PM user can set a Connection's URL, and this client calls it from PM's
// runtime cluster. So it does not follow redirects, and unless
// allowPrivateAddresses is set, it refuses to connect to addresses that are
// not public.
func newHTTPClient(caDir string, allowPrivateAddresses bool) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !allowPrivateAddresses {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: refuseNonPublicAddress}
		transport.DialContext = dialer.DialContext
	}
	if caDir != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		entries, err := os.ReadDir(caDir)
		if err != nil {
			return nil, fmt.Errorf("read CA directory %s: %w", caDir, err)
		}
		for _, e := range entries {
			path := filepath.Join(caDir, e.Name())
			// Stat follows symlinks, which a mounted ConfigMap uses for its keys.
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			pem, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("read CA bundle %s: %w", path, err)
			}
			pool.AppendCertsFromPEM(pem)
		}
		transport.TLSClientConfig = &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}
	}
	return &http.Client{
		Timeout:   httpTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

var errNonPublicAddress = errors.New("refusing to connect to a non-public address")

// dialErrorForStatus returns err for a Connection's status. A refused dial
// error names the address the URL resolved to, which the user must not learn.
func dialErrorForStatus(err error) error {
	if errors.Is(err, errNonPublicAddress) {
		return errNonPublicAddress
	}
	return err
}

// sharedAddressSpace is 100.64.0.0/10 (RFC 6598), used by carrier-grade NAT
// and some cluster networks. netip does not count it as private.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// refuseNonPublicAddress is a net.Dialer Control function. It runs on the
// resolved IP being connected to, so DNS cannot point around it.
func refuseNonPublicAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || sharedAddressSpace.Contains(ip) {
		return errNonPublicAddress
	}
	return nil
}
