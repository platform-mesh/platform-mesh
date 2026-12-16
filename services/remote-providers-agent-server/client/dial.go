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

package client

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"syscall"
)

// ErrNonPublicAddress is returned by RefuseNonPublicAddress.
var ErrNonPublicAddress = errors.New("refusing to connect to a non-public address")

// sharedAddressSpace is 100.64.0.0/10 (RFC 6598), used by carrier-grade NAT
// and some cluster networks. netip does not count it as private.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func refuseNonPublicAddress(address string) error {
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
		return ErrNonPublicAddress
	}
	return nil
}

// HTTPSProxySet reports whether HTTPS_PROXY (or https_proxy) is set. Behind a
// proxy, RefuseNonPublicAddress only sees the proxy's address.
func HTTPSProxySet() bool {
	return os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != ""
}

// RefuseNonPublicAddressDialer is a net.Dialer Control function. It refuses
// loopback, private, link-local, multicast and unspecified addresses. It
// checks the resolved IP, so a DNS name cannot get around it.
//
// It only catches obvious mistakes. Restrict egress with NetworkPolicy.
func RefuseNonPublicAddressDialer(_, address string, _ syscall.RawConn) error {
	return refuseNonPublicAddress(address)
}
