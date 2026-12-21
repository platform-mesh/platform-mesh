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

// Package authorization defines the authorization backends and managed role bindings.
package authorization

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Backend identifies the engine that enforces Platform Mesh authorization.
type Backend string

const (
	BackendOpenFGA Backend = "openfga"
	BackendKube    Backend = "kube"
)

// ParseBackend validates a backend name.
func ParseBackend(value string) (Backend, error) {
	backend := Backend(value)
	switch backend {
	case BackendOpenFGA, BackendKube:
		return backend, nil
	default:
		return "", fmt.Errorf("invalid authorization backend %q, want %s or %s", value, BackendOpenFGA, BackendKube)
	}
}

// IsInternalAPIExport reports whether the platform already supplies the export's authorization.
func IsInternalAPIExport(name string) bool {
	switch name {
	case GroupName, PolicyExportName, "core.platform-mesh.io", "system.platform-mesh.io",
		"providers.platform-mesh.io", "connections.providers.platform-mesh.io", "ui.platform-mesh.io",
		"gateway.platform-mesh.io", "keycloak.platform-mesh.io", "openfga.platform-mesh.io",
		"provider-openfga.platform-mesh.io", "fga.platform-mesh.io", "provider-fga.platform-mesh.io":
		return true
	default:
		return strings.HasSuffix(name, "kcp.io")
	}
}

// OpenFGAUser returns the tuple key for a single authenticated kcp user.
// Keep the original identity: replacing separators can merge unrelated users.
func OpenFGAUser(name string) (string, error) {
	const prefix = "user:"
	if name == "" || name == "*" || len(prefix)+len(name) > 512 || !utf8.ValidString(name) ||
		strings.ContainsAny(name, ":# ") || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("username cannot be represented as an OpenFGA user")
	}
	return prefix + name, nil
}

const (
	GroupName        = "authorization.platform-mesh.io"
	PolicyExportName = "authorization-policies.platform-mesh.io"
	ManagedLabel     = GroupName + "/managed"
	InheritedLabel   = GroupName + "/inherited"
	// CreatorLabel marks the creator's owner binding.
	CreatorLabel = GroupName + "/creator"
	// CreatorPublishedAnnotation records that the creator binding was published.
	CreatorPublishedAnnotation = GroupName + "/creator-published"
	// ManagedByLabel identifies the component that created an assignment.
	ManagedByLabel = GroupName + "/managed-by"
	// PolicyLabel records the UID of the APIExportPolicy managing an RBAC object.
	PolicyLabel = GroupName + "/policy"
	// ExportRefAnnotation records the export reference from the previous reconciliation.
	ExportRefAnnotation = GroupName + "/export-ref"

	Owner  = "owner"
	Member = "member"
)

// RoleName returns the ClusterRole name for an account role.
func RoleName(role string) string { return "platform-mesh:" + role }

// RoleOf identifies an assignment and returns its account role.
func RoleOf(binding *rbacv1.ClusterRoleBinding) (string, bool) {
	if binding == nil || binding.Labels[ManagedLabel] != "true" || binding.RoleRef.APIGroup != rbacv1.GroupName || binding.RoleRef.Kind != "ClusterRole" {
		return "", false
	}
	if _, inherited := binding.Labels[InheritedLabel]; inherited {
		return "", false
	}
	switch binding.RoleRef.Name {
	case RoleName(Owner):
		return Owner, true
	case RoleName(Member):
		return Member, true
	default:
		return "", false
	}
}

// NewBinding creates an assignment of an account role to a User.
func NewBinding(name, role, user string) *rbacv1.ClusterRoleBinding {
	return &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{ManagedLabel: "true"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: RoleName(role)},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}},
	}
}

// NamespaceRoleName returns the ClusterRole name for a namespaced assignment.
// These ClusterRoles only contain rules for namespaced resources.
func NamespaceRoleName(role string) string { return "platform-mesh:namespace:" + role }

// NamespaceRoleOf identifies a managed assignment in a namespace.
func NamespaceRoleOf(binding *rbacv1.RoleBinding) (string, bool) {
	if binding == nil || binding.Namespace == "" || binding.Labels[ManagedLabel] != "true" || binding.RoleRef.APIGroup != rbacv1.GroupName || binding.RoleRef.Kind != "ClusterRole" {
		return "", false
	}
	if _, inherited := binding.Labels[InheritedLabel]; inherited {
		return "", false
	}
	switch binding.RoleRef.Name {
	case NamespaceRoleName(Owner):
		return Owner, true
	case NamespaceRoleName(Member):
		return Member, true
	default:
		return "", false
	}
}

// NewNamespaceBinding creates an assignment of a namespace role to a User.
func NewNamespaceBinding(namespace, name, role, user string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: map[string]string{ManagedLabel: "true"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: NamespaceRoleName(role)},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}},
	}
}

// RoleAssignmentBindingName returns a stable name for a direct assignment to one user.
func RoleAssignmentBindingName(role, user string) string {
	digest := sha256.Sum256([]byte(user))
	return fmt.Sprintf("%s-%x", role, digest[:8])
}

// LegacyWorkspace identifies an account workspace and its source store at the
// point when the legacy authorization writers have drained.
type LegacyWorkspace struct {
	Cluster string `json:"cluster"`
	Origin  string `json:"origin"`
	Name    string `json:"name"`
	StoreID string `json:"storeID"`
}
