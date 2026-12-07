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

// RoleAssignmentFinalizer protects backend cleanup before assignment deletion.
const RoleAssignmentFinalizer = "authorization.platform-mesh.io/projection"

// Roles currently supported by RoleAssignment.
const (
	RoleAssignmentRoleOwner  = "owner"
	RoleAssignmentRoleMember = "member"
)

// RoleAssignmentSubject identifies an authenticated principal.
type RoleAssignmentSubject struct {
	// +kubebuilder:validation:Enum=User
	Kind string `json:"kind"`
	// Name is the kcp username of the principal. With the default Keycloak
	// setup this is the user's email address.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="self != '*' && !self.contains('#')",message="a role assignment must identify one user"
	Name string `json:"name"`
}

// RoleAssignmentSpec is experimental authorization intent for the contents
// of the workspace the assignment lives in.
// +kubebuilder:validation:XValidation:rule="self.subject == oldSelf.subject",message="subject is immutable"
// +kubebuilder:validation:XValidation:rule="self.roleRef == oldSelf.roleRef",message="roleRef is immutable"
type RoleAssignmentSpec struct {
	Subject RoleAssignmentSubject `json:"subject"`
	// RoleRef names the granted role. Descendant accounts inherit owner.
	// +kubebuilder:validation:Enum=owner;member
	RoleRef string `json:"roleRef"`
}

// RoleAssignmentStatus records observed projection.
type RoleAssignmentStatus struct {
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// RoleAssignment is an experimental, backend-neutral role assignment. It lives in the
// account workspace whose contents it governs, like a RoleBinding.
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status
type RoleAssignment struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              RoleAssignmentSpec   `json:"spec"`
	Status            RoleAssignmentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type RoleAssignmentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RoleAssignment `json:"items"`
}
