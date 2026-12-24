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

package authorization

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	rbacv1 "k8s.io/api/rbac/v1"
)

func TestRoleOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		role string
		edit func(*rbacv1.ClusterRoleBinding)
		want string
	}{
		{name: "owner", role: Owner, want: Owner},
		{name: "member", role: Member, want: Member},
		{name: "another role", role: "admin"},
		{name: "unlabelled", role: Owner, edit: func(b *rbacv1.ClusterRoleBinding) { delete(b.Labels, ManagedLabel) }},
		{name: "not managed", role: Owner, edit: func(b *rbacv1.ClusterRoleBinding) { b.Labels[ManagedLabel] = "false" }},
		{name: "inherited", role: Owner, edit: func(b *rbacv1.ClusterRoleBinding) { b.Labels[InheritedLabel] = "" }},
		{name: "different kind", role: Owner, edit: func(b *rbacv1.ClusterRoleBinding) { b.RoleRef.Kind = "Role" }},
		{name: "different API group", role: Owner, edit: func(b *rbacv1.ClusterRoleBinding) { b.RoleRef.APIGroup = "example.com" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBinding("assignment", tc.role, "alice")
			if tc.edit != nil {
				tc.edit(b)
			}
			role, ok := RoleOf(b)
			require.Equal(t, tc.want != "", ok)
			require.Equal(t, tc.want, role)
		})
	}
}

func TestParseBackend(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  Backend
	}{
		{value: "openfga", want: BackendOpenFGA},
		{value: "kube", want: BackendKube},
		{value: "rbac"},
		{value: ""},
	} {
		t.Run(tc.value, func(t *testing.T) {
			got, err := ParseBackend(tc.value)
			require.Equal(t, tc.want, got)
			if tc.want == "" {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestNamespaceRoleOf(t *testing.T) {
	for _, tc := range []struct {
		name string
		role string
		edit func(*rbacv1.RoleBinding)
		want string
	}{
		{name: "owner", role: Owner, want: Owner},
		{name: "member", role: Member, want: Member},
		{name: "unknown role", role: "admin"},
		{name: "account role", role: Owner, edit: func(b *rbacv1.RoleBinding) { b.RoleRef.Name = RoleName(Owner) }},
		{name: "unlabelled", role: Owner, edit: func(b *rbacv1.RoleBinding) { delete(b.Labels, ManagedLabel) }},
		{name: "inherited", role: Owner, edit: func(b *rbacv1.RoleBinding) { b.Labels[InheritedLabel] = "" }},
		{name: "other kind", role: Owner, edit: func(b *rbacv1.RoleBinding) { b.RoleRef.Kind = "Role" }},
		{name: "other API group", role: Owner, edit: func(b *rbacv1.RoleBinding) { b.RoleRef.APIGroup = "example.com" }},
		{name: "missing namespace", role: Owner, edit: func(b *rbacv1.RoleBinding) { b.Namespace = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding := NewNamespaceBinding("team", "assignment", tc.role, "alice")
			require.Equal(t, "team", binding.Namespace)
			require.Equal(t, []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: "alice"}}, binding.Subjects)
			if tc.edit != nil {
				tc.edit(binding)
			}
			role, ok := NamespaceRoleOf(binding)
			require.Equal(t, tc.want != "", ok)
			require.Equal(t, tc.want, role)
		})
	}
}

func TestOpenFGAUser(t *testing.T) {
	for _, id := range []string{"oidc:alice", "team#member", "*", "", "two words", "a	control", strings.Repeat("x", 508)} {
		_, err := OpenFGAUser(id)
		require.Error(t, err, "username %q", id)
	}
	for _, id := range []string{"alice@example.com", "oidc.alice", "alice%2E", strings.Repeat("x", 507)} {
		user, err := OpenFGAUser(id)
		require.NoError(t, err)
		require.Equal(t, "user:"+id, user)
	}
}

func TestIsInternalAPIExport(t *testing.T) {
	for _, name := range []string{GroupName, PolicyExportName, "gateway.platform-mesh.io", "connections.providers.platform-mesh.io", "tenancy.kcp.io"} {
		require.True(t, IsInternalAPIExport(name), name)
	}
	require.False(t, IsInternalAPIExport("widgets.example.com"))
}
