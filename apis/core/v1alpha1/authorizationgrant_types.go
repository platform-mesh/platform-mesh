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

package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// AuthorizationGrantFinalizer protects backend cleanup before grant deletion.
const AuthorizationGrantFinalizer = "core.platform-mesh.io/authorization-projection"

// Roles currently supported by AuthorizationGrant.
const (
	AuthorizationGrantRoleOwner  = "owner"
	AuthorizationGrantRoleMember = "member"
)

// GrantSubject identifies an authenticated principal.
type GrantSubject struct {
	// +kubebuilder:validation:Enum=User
	Kind string `json:"kind"`
	// Name is the kcp username of the principal. With the default Keycloak
	// setup this is the user's email address.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// AuthorizationGrantSpec is experimental authorization intent for the contents
// of the workspace the grant lives in.
// +kubebuilder:validation:XValidation:rule="self.subject == oldSelf.subject",message="subject is immutable"
// +kubebuilder:validation:XValidation:rule="self.roleRef == oldSelf.roleRef",message="roleRef is immutable"
type AuthorizationGrantSpec struct {
	Subject GrantSubject `json:"subject"`
	// RoleRef names the granted role. On the OpenFGA backend owner is inherited
	// by descendant workspaces; on the RBAC backend both roles are local.
	// +kubebuilder:validation:Enum=owner;member
	RoleRef string `json:"roleRef"`
}

// AuthorizationGrantStatus records observed projection.
type AuthorizationGrantStatus struct {
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// AuthorizationGrant is an experimental, backend-neutral grant. It lives in the
// account workspace whose contents it governs, like a RoleBinding.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status
type AuthorizationGrant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              AuthorizationGrantSpec   `json:"spec"`
	Status            AuthorizationGrantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type AuthorizationGrantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AuthorizationGrant `json:"items"`
}
