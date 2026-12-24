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

package server

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Both roles have gRPC TLS flags; in one process each must reach its own
// options (flags with the same name would only be registered once).
func TestServerCommandPassesTLSFlagsToBothRoles(t *testing.T) {
	cmd := NewCommand()

	require.NoError(t, cmd.ParseFlags([]string{
		"--grpc-server-tls-cert-file=/srv/tls.crt",
		"--grpc-server-tls-key-file=/srv/tls.key",
		"--grpc-server-tls-client-ca-file=/srv/ca.crt",
		"--grpc-client-tls-cert-file=/cli/tls.crt",
		"--grpc-client-tls-key-file=/cli/tls.key",
		"--grpc-client-tls-ca-file=/cli/ca.crt",
		"--grpc-disconnect-ready-grace=1m",
	}))

	for flag, want := range map[string]string{
		"grpc-server-tls-cert-file":      "/srv/tls.crt",
		"grpc-server-tls-key-file":       "/srv/tls.key",
		"grpc-server-tls-client-ca-file": "/srv/ca.crt",
		"grpc-client-tls-cert-file":      "/cli/tls.crt",
		"grpc-client-tls-key-file":       "/cli/tls.key",
		"grpc-client-tls-ca-file":        "/cli/ca.crt",
		"grpc-disconnect-ready-grace":    "1m0s",
	} {
		f := cmd.Flags().Lookup(flag)
		require.NotNil(t, f, flag)
		assert.Equal(t, want, f.Value.String(), flag)
	}
}
