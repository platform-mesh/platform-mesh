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

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Conditions for the Tenant type.
const (
	// TenantReady reports whether the registration token is ready.
	TenantReady = "Ready"
)

// Reasons for the TenantReady condition.
const (
	// TenantReadyReason is set when the registration token is ready.
	TenantReadyReason = "TokenReady"

	// TenantNotReadyAwaitingSecretReason is set when the registration token
	// Secret is malformed, or not controlled by the Tenant.
	TenantNotReadyAwaitingSecretReason = "AwaitingSecretWrite"
)

const (
	// RegistrationTokenSecretKey is the Secret data key of the
	// registration token.
	RegistrationTokenSecretKey = "registrationToken"

	// TokenIDLabelKey is set on the registration token Secret. Its value
	// is the token ID.
	TokenIDLabelKey = "remote.providers.platform-mesh.io/token-id"
)

// RegistrationTokenSecretName returns the name of the Tenant's registration
// token Secret.
func RegistrationTokenSecretName(tenantName string) string {
	return tenantName + "-registration-token"
}

// TenantSpec defines the desired state of a Tenant.
type TenantSpec struct{}

// TenantStatus defines the observed state of a Tenant.
type TenantStatus struct {
	// tokenID is the public part of the Tenant's registration token.
	// +optional
	TokenID string `json:"tokenID,omitempty"`

	// registrationTokenSecretRef references the Secret holding the
	// registration token. Deleting the Secret rotates the token.
	// +optional
	RegistrationTokenSecretRef *corev1.SecretReference `json:"registrationTokenSecretRef,omitempty"`

	// conditions represent the current state of the Tenant.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:JSONPath=".status.tokenID",name="TokenID",type=string,priority=1
// +kubebuilder:printcolumn:JSONPath=".metadata.creationTimestamp",name="Age",type=date
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 52",message="name must be at most 52 characters"

// Tenant is a Platform Mesh instance allowed to deliver kubeconfigs to this
// cluster. Each delivered kubeconfig becomes a TenantConnection.
type Tenant struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec defines the desired state of Tenant.
	// +required
	Spec TenantSpec `json:"spec"`

	// status defines the observed state of Tenant.
	// +optional
	Status TenantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// TenantList contains a list of Tenant.
type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Tenant `json:"items"`
}

func (t *Tenant) GetConditions() []metav1.Condition {
	return t.Status.Conditions
}

func (t *Tenant) SetConditions(conditions []metav1.Condition) {
	t.Status.Conditions = conditions
}
