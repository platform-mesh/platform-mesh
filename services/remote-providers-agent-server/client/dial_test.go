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
	"testing"
)

func TestRefuseNonPublicAddressDialer(t *testing.T) {
	for _, tc := range []struct {
		address string
		refused bool
	}{
		{address: "127.0.0.1:443", refused: true},
		{address: "10.0.0.1:443", refused: true},
		{address: "172.16.0.1:443", refused: true},
		{address: "192.168.1.1:443", refused: true},
		{address: "100.64.0.1:443", refused: true},
		{address: "169.254.169.254:443", refused: true},
		{address: "0.0.0.0:443", refused: true},
		{address: "[::1]:443", refused: true},
		{address: "[fd00::1]:443", refused: true},
		{address: "[fe80::1]:443", refused: true},
		{address: "[::ffff:10.0.0.1]:443", refused: true},
		{address: "8.8.8.8:443", refused: false},
		{address: "[2001:4860:4860::8888]:443", refused: false},
	} {
		t.Run(tc.address, func(t *testing.T) {
			err := RefuseNonPublicAddressDialer("tcp", tc.address, nil)
			if tc.refused && !errors.Is(err, ErrNonPublicAddress) {
				t.Errorf("got %v, want ErrNonPublicAddress", err)
			}
			if !tc.refused && err != nil {
				t.Errorf("got %v, want nil", err)
			}
		})
	}
}

func TestHTTPSProxySet(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	if HTTPSProxySet() {
		t.Error("HTTPSProxySet() = true without a proxy")
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "http://proxy.example:3128")
			if !HTTPSProxySet() {
				t.Errorf("HTTPSProxySet() = false with %s set", name)
			}
		})
	}
}
