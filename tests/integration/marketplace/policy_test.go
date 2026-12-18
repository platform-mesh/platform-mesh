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

package marketplace

import (
	"testing"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"
	"go.platform-mesh.io/platform-mesh/tests/framework/fixtures"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
)

func TestPolicyAcrossShards(t *testing.T) {
	instance, err := kcp.Default(t.Context())
	require.NoError(t, err, "starting the shared kcp")
	platform := fixtures.Install(t, instance,
		fixtures.WithResources(kcpmanifests.Resources, "01-platform-mesh-system/*marketplace.platform-mesh.io.yaml"),
	)
	startController(t, instance, platform)

	provider := createWorkspace(t, instance, "root:marketplace-provider-", kcptc.ShardA)
	org := createWorkspace(t, instance, "root:marketplace-org-", kcptc.ShardB)
	teamA := createWorkspace(t, instance, org.path+":team-a", kcptc.ShardA)
	teamB := createWorkspace(t, instance, org.path+":team-b", kcptc.ShardB)
	outside := createWorkspace(t, instance, "root:marketplace-outside-", kcptc.ShardA)

	createExport(t, provider, "storage")
	bindProvidersExport(t, platform, provider)

	bindTenantsExport(t, platform, outside)
	bindTenantsExport(t, platform, org)
	bindTenantsExport(t, platform, teamA)
	bindTenantsExport(t, platform, teamB)

	bindPoliciesExport(t, platform, org)
	createPolicy(t, org, "engineering", pmmarketplacev1alpha1.PolicySpec{
		Subjects: []pmmarketplacev1alpha1.Subject{{Path: org.path + ":*"}},
		Rules: []pmmarketplacev1alpha1.Rule{{
			Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
			Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: provider.cluster, Name: "storage"}},
		}},
	})

	ready := waitReady(t, org, "engineering")
	require.Equal(t, "Applied", ready.Reason,
		"policy engineering on %s must be applied in %s on %s: %s", kcptc.ShardB, provider.path, kcptc.ShardA, ready.Message)

	binding := "marketplace:" + org.cluster + ":engineering:storage"
	subjects := waitForSubjects(t, provider, binding, 3)

	require.ElementsMatch(t, []string{org.bindGroup(), teamA.bindGroup(), teamB.bindGroup()}, subjects,
		"the ClusterRoleBinding in %s must name the org and both teams, not %s outside the org", provider.path, outside.path)

	t.Run("ClusterRoleBinding deleted in the provider workspace", func(t *testing.T) {
		deleteClusterRoleBinding(t, provider, binding)

		subjects := waitForSubjects(t, provider, binding, 3)

		require.ElementsMatch(t, []string{org.bindGroup(), teamA.bindGroup(), teamB.bindGroup()}, subjects,
			"the ClusterRoleBinding deleted in %s must come back with the org and both teams", provider.path)
	})

	t.Run("account that binds the tenants export later", func(t *testing.T) {
		teamC := createWorkspace(t, instance, org.path+":team-c", kcptc.ShardA)
		bindTenantsExport(t, platform, teamC)

		subjects := waitForSubjects(t, provider, binding, 4)

		require.ElementsMatch(t, []string{org.bindGroup(), teamA.bindGroup(), teamB.bindGroup(), teamC.bindGroup()}, subjects,
			"the ClusterRoleBinding in %s must gain %s once it binds the tenants export", provider.path, teamC.path)
	})
}
