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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Conditions for the Tenant type.
const (
	// TenantReady is the condition type reported on
	// Tenant.status.conditions.
	TenantReady = "Ready"
)

// Reasons for the TenantReady condition.
const (
	// TenantReadyReason: the registration token has been minted and the
	// current state of the status reflects it.
	TenantReadyReason = "TokenReady"

	// TenantNotReadyAwaitingSecretReason: the Secret holding the
	// registration token is present but missing or malformed; the
	// controller is waiting for it to be rewritten correctly.
	TenantNotReadyAwaitingSecretReason = "AwaitingSecretWrite"
)

const (
	// RegistrationTokenSecretKey is the Secret data key under which
	// the registration token is stored.
	RegistrationTokenSecretKey = "registrationToken"

	// TokenIDLabelKey is name of the label to note down the associated
	// token ID (e.g. on the managed kubeconfig Secret).
	TokenIDLabelKey = "remote.providers.platform-mesh.io/token-id"
)

// TenantSpec defines the desired state of a Tenant.
type TenantSpec struct{}

// TenantStatus defines the observed state of a Tenant.
type TenantStatus struct {
	// tokenID is the public portion of the registration token minted for
	// this tenant. The full token lives in a Secret.
	// +optional
	TokenID string `json:"tokenID,omitempty"`

	// conditions represent the current state of the Tenant.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// observedGeneration is the last generation reconciled by the
	// remote providers agent.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:JSONPath=".status.tokenID",name="TokenID",type=string,priority=1
// +kubebuilder:printcolumn:JSONPath=".metadata.creationTimestamp",name="Age",type=date

// Tenant is a standing authorization on the remote provider's cluster for
// a PM instance to deliver kubeconfigs via /connect. On creation, the
// remote providers agent mints a registration token (tokenID + HMAC
// secret), writes the full token into a Secret, and starts serving
// /connect calls authenticated against that tenant's HMAC secret. One
// Tenant maps to many TenantConnection objects over time.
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
