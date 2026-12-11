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

package e2e

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/platform-mesh/tests/framework/pm"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// Shards counts the kcp shards, with a client of the root workspace.
func Shards(ctx context.Context, root ctrlruntimeclient.Client) (int, error) {
	var shards kcpcorev1alpha1.ShardList
	if err := root.List(ctx, &shards); err != nil {
		return 0, fmt.Errorf("listing the kcp shards: %w", err)
	}
	return len(shards.Items), nil
}

// RequireShards skips the test unless the kcp of the installation has at
// least n shards.
func RequireShards(t testing.TB, n int) {
	t.Helper()
	root, err := pm.NewClient(pm.KCP(t, "root"))
	require.NoError(t, err)
	got, err := Shards(t.Context(), root)
	require.NoError(t, err)
	if got < n {
		t.Skipf("needs at least %d kcp shards, the installation has %d", n, got)
	}
}

// RequireKeycloak skips the test unless the installation has Keycloak. The
// environment of the e2e tests has KEYCLOAK_BASE_URL only then:
// contrib/tilt/env.sh sets it when the cluster has Keycloak's admin secret.
func RequireKeycloak(t testing.TB) {
	t.Helper()
	if os.Getenv("KEYCLOAK_BASE_URL") == "" {
		t.Skip("needs Keycloak, the installation has none (KEYCLOAK_BASE_URL is not set)")
	}
}
