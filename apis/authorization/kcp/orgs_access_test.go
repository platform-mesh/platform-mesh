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

package kcp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestEnsureOrgsAccess(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, rbacv1.AddToScheme(scheme))
	orgs := fake.NewClientBuilder().WithScheme(scheme).Build()
	key := ctrlruntimeclient.ObjectKey{Name: OrgsAccessName}

	require.NoError(t, EnsureOrgsAccess(t.Context(), orgs))

	// A change by hand is reverted, a second run is no error.
	var role rbacv1.ClusterRole
	require.NoError(t, orgs.Get(t.Context(), key, &role))
	role.Rules = nil
	require.NoError(t, orgs.Update(t.Context(), &role))
	require.NoError(t, EnsureOrgsAccess(t.Context(), orgs))

	require.NoError(t, orgs.Get(t.Context(), key, &role))
	assert.Equal(t, []rbacv1.PolicyRule{
		{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"create", "get", "list", "watch"}},
	}, role.Rules, "no update or delete: those need a role on the organization")

	var binding rbacv1.ClusterRoleBinding
	require.NoError(t, orgs.Get(t.Context(), key, &binding))
	assert.Equal(t, OrgsAccessName, binding.RoleRef.Name)
	assert.Equal(t, []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.GroupKind, Name: "system:authenticated"}}, binding.Subjects)
}
