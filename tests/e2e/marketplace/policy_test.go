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
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	"k8s.io/apimachinery/pkg/util/rand"
)

func TestBindWithPolicy(t *testing.T) {
	kcp := pm.KCP(t, "")
	id := rand.String(8)

	owner := fmt.Sprintf("owner-%s@example.com", id)
	org := "e2e-marketplace-" + id
	orgPath := tenant.OrganizationPath(org)
	teamAPath := orgPath + ":team-a"
	projectPath := teamAPath + ":project"
	teamBPath := orgPath + ":team-b"

	otherOwner := fmt.Sprintf("other-owner-%s@example.com", id)
	otherOrg := "e2e-marketplace-other-" + id
	otherOrgPath := tenant.OrganizationPath(otherOrg)
	otherTeamPath := otherOrgPath + ":team"

	provider := createProviderWorkspace(t, kcp, "e2e-marketplace-"+id)
	createExport(t, kcp, provider.path, "storage")
	bindProvidersExport(t, kcp, provider.path)

	createOrganization(t, kcp, org, owner)
	createAccount(t, kcp, orgPath, "team-a", owner)
	createAccount(t, kcp, teamAPath, "project", owner)
	createAccount(t, kcp, orgPath, "team-b", owner)

	bindTenancyExport(t, kcp, orgPath)
	bindTenancyExport(t, kcp, teamAPath)
	bindTenancyExport(t, kcp, projectPath)

	createOrganization(t, kcp, otherOrg, otherOwner)
	createAccount(t, kcp, otherOrgPath, "team", otherOwner)
	bindTenancyExport(t, kcp, otherTeamPath)

	bindPoliciesExport(t, kcp, orgPath)
	createPolicy(t, kcp, orgPath, "engineering", pmmarketplacev1alpha1.PolicySpec{
		Subjects: []pmmarketplacev1alpha1.Subject{{Path: orgPath + ":*"}},
		Rules: []pmmarketplacev1alpha1.Rule{{
			Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
			Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: provider.cluster, Name: "storage"}},
		}},
	})
	ready := waitReady(t, kcp, orgPath, "engineering")
	require.Equal(t, "Applied", ready.Reason,
		"policy engineering must be applied in %s: %s", provider.path, ready.Message)

	user := logIn(t, kcp, org, owner)
	otherUser := logIn(t, kcp, otherOrg, otherOwner)

	cases := []struct {
		name      string
		workspace string
	}{
		{name: "org workspace", workspace: orgPath},
		{name: "account", workspace: teamAPath},
		{name: "account inside an account", workspace: projectPath},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := bindWithin(t, time.Minute, user, c.workspace, provider.path, "storage")

			require.NoError(t, err,
				"policy engineering covers %s, so %s must be allowed to bind there", c.workspace, owner)
			wait.APIBindingBound(t, tenant.Client(t, kcp, c.workspace), "storage")
		})
	}

	t.Run("account that binds the tenancy export late", func(t *testing.T) {
		refused := bindWithin(t, time.Minute, user, teamBPath, provider.path, "storage")

		require.ErrorContains(t, refused, "no permission to bind to export",
			"%s does not bind the tenancy export, so %s must be refused there", teamBPath, owner)

		bindTenancyExport(t, kcp, teamBPath)

		err := bindWithin(t, time.Minute, user, teamBPath, provider.path, "storage")

		require.NoError(t, err,
			"%s now binds the tenancy export, so %s must be allowed to bind there", teamBPath, owner)
		wait.APIBindingBound(t, tenant.Client(t, kcp, teamBPath), "storage")
	})

	t.Run("user of another org", func(t *testing.T) {
		err := bindWithin(t, time.Minute, otherUser, otherTeamPath, provider.path, "storage")

		require.ErrorContains(t, err, "no permission to bind to export",
			"%s is not in the org policy engineering names, so %s must be refused there", otherTeamPath, otherOwner)
	})

	t.Run("after the policy is deleted", func(t *testing.T) {
		createExport(t, kcp, provider.path, "backup")
		createPolicy(t, kcp, orgPath, "temporary", pmmarketplacev1alpha1.PolicySpec{
			Subjects: []pmmarketplacev1alpha1.Subject{{Path: orgPath + ":*"}},
			Rules: []pmmarketplacev1alpha1.Rule{{
				Verbs:   []pmmarketplacev1alpha1.Verb{pmmarketplacev1alpha1.Bind},
				Exports: []pmmarketplacev1alpha1.ExportReference{{Cluster: provider.cluster, Name: "backup"}},
			}},
		})
		waitReady(t, kcp, orgPath, "temporary")
		bound := bindWithin(t, time.Minute, user, teamAPath, provider.path, "backup")
		require.NoError(t, bound,
			"policy temporary covers %s, so %s must be allowed to bind there", teamAPath, owner)

		deletePolicy(t, kcp, orgPath, "temporary")

		err := bindUntilRefused(t, time.Minute, user, projectPath, provider.path, "backup")

		require.ErrorContains(t, err, "no permission to bind to export",
			"policy temporary is deleted, so a new bind of %s in %s must be refused", owner, projectPath)
		stillBound := wait.CheckAPIBindingBound(t.Context(), tenant.Client(t, kcp, teamAPath), "backup")
		require.NoError(t, stillBound,
			"the binding in %s must stay Bound after the policy is deleted", teamAPath)
	})
}
