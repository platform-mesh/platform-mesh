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

package migrations

import (
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

func TestAuthorizationBindings(t *testing.T) {
	t.Parallel()
	export := &kcpapisv1alpha2.APIExport{
		ObjectMeta: metav1.ObjectMeta{Name: pmauthorization.GroupName},
	}
	for _, resource := range []string{"clusterroles", "clusterrolebindings", "rolebindings"} {
		export.Spec.PermissionClaims = append(export.Spec.PermissionClaims, kcpapisv1alpha2.PermissionClaim{
			GroupResource: kcpapisv1alpha2.GroupResource{Group: rbacv1.GroupName, Resource: resource},
			Verbs:         []string{"get", "list", "watch"},
			DefaultSelector: &kcpapisv1alpha2.PermissionClaimSelector{
				LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{pmauthorization.ManagedLabel: "true"}},
			},
		})
	}

	pending := readyWorkspace("pending")
	pending.Status.Phase = kcpcorev1alpha1.LogicalClusterPhaseInitializing
	orgs := keycloakMigrationClient(readyWorkspace("acme"), pending)
	org := keycloakMigrationClient(readyWorkspace("account"))
	account := keycloakMigrationClient()
	providers := keycloakMigrationClient(readyWorkspace("httpbin"), readyWorkspace(providersSystemName))
	provider := keycloakMigrationClient()
	helper := new(mocks.KcpHelper)
	helper.EXPECT().NewKcpClient(mock.Anything, platformMeshSystemPath).Return(keycloakMigrationClient(export), nil)
	helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).Return(orgs, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, orgsPath+":acme").Return(org, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, orgsPath+":acme:account").Return(account, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, providersPath).Return(providers, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, providersPath+":httpbin").Return(provider, nil)

	for range 2 {
		require.NoError(t, authorizationBindings{}.Run(t.Context(), Deps{KcpHelper: helper, Config: &rest.Config{}}))
		for _, c := range []ctrlruntimeclient.Client{orgs, org, account, provider} {
			var bindings kcpapisv1alpha2.APIBindingList
			require.NoError(t, c.List(t.Context(), &bindings))
			require.Len(t, bindings.Items, 1)
			spec := bindings.Items[0].Spec
			require.Equal(t, pmauthorization.GroupName, spec.Reference.Export.Name)
			require.Equal(t, platformMeshSystemPath, spec.Reference.Export.Path)
			require.Len(t, spec.PermissionClaims, len(export.Spec.PermissionClaims))
			for i, claim := range spec.PermissionClaims {
				require.Equal(t, export.Spec.PermissionClaims[i].Resource, claim.Resource)
				require.Equal(t, kcpapisv1alpha2.ClaimAccepted, claim.State)
				require.Equal(t, *export.Spec.PermissionClaims[i].DefaultSelector, claim.Selector)
			}
		}
	}
}
