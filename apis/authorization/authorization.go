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

// Package authorization defines the authorization backends and account role bindings.
package authorization

import (
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Backend identifies the engine that enforces account authorization.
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

const (
	GroupName      = "authorization.platform-mesh.io"
	ManagedLabel   = GroupName + "/managed"
	InheritedLabel = GroupName + "/inherited"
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
	// ValidationLabel marks bindings created by the validation runner.
	ValidationLabel = GroupName + "/validation"
	// ProbeAnnotation marks metadata changes made by dry-run access checks.
	ProbeAnnotation = GroupName + "/probe"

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
