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

// Phase values on TenantConnectionStatus.
const (
	// TenantConnectionPhaseActive means the kubeconfig's token is valid
	// and kept renewed.
	TenantConnectionPhaseActive = "Active"

	// TenantConnectionPhaseRevoked means the kubeconfig's token has
	// expired. It becomes Active again when Platform Mesh delivers a new one.
	TenantConnectionPhaseRevoked = "Revoked"
)

// Conditions for the TenantConnection type.
const (
	// TenantConnectionRenewed reports whether the kubeconfig's token is valid
	// and kept renewed.
	TenantConnectionRenewed = "Renewed"
)

// Reasons for the TenantConnectionRenewed condition.
const (
	// TenantConnectionTokenValidReason is set when the token is valid, and is
	// renewed before it expires.
	TenantConnectionTokenValidReason = "TokenValid"

	// TenantConnectionRenewalFailedReason is set when renewing the token
	// failed. The message says why.
	TenantConnectionRenewalFailedReason = "RenewalFailed"

	// TenantConnectionTokenExpiredReason is set when the token has expired and
	// can no longer be renewed. A new delivery from Platform Mesh replaces it.
	TenantConnectionTokenExpiredReason = "TokenExpired"
)

// Labels on kubeconfig Secrets and TenantConnections.
const (
	// KubeconfigLabelKey is set to "true" on kubeconfig Secrets.
	KubeconfigLabelKey = "remote.providers.platform-mesh.io/kubeconfig"

	// TenantLabelKey is set on kubeconfig Secrets and TenantConnections.
	// Its value is the name of the owning Tenant.
	TenantLabelKey = "remote.providers.platform-mesh.io/tenant"

	// TenantConnectionLabelKey is set on kubeconfig Secrets. Its value is
	// the name of the TenantConnection the Secret belongs to.
	TenantConnectionLabelKey = "remote.providers.platform-mesh.io/tenant-connection"
)

// TenantConnectionSpec defines the desired state of a TenantConnection.
type TenantConnectionSpec struct {
	// tenantRef references the Tenant the connection was delivered for.
	// +required
	TenantRef corev1.LocalObjectReference `json:"tenantRef"`

	// kubeconfigSecretRef references the Secret holding the kubeconfig.
	// +optional
	KubeconfigSecretRef *corev1.SecretReference `json:"kubeconfigSecretRef,omitempty"`
}

// TenantConnectionStatus defines the observed state of a TenantConnection.
type TenantConnectionStatus struct {
	// phase is Active or Revoked.
	// +optional
	Phase string `json:"phase,omitempty"`

	// lastRefreshed is when the kubeconfig's token was last renewed.
	// +optional
	LastRefreshed *metav1.Time `json:"lastRefreshed,omitempty"`

	// conditions represent the current state of the TenantConnection.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:JSONPath=".spec.tenantRef.name",name="Tenant",type=string
// +kubebuilder:printcolumn:JSONPath=".status.phase",name="Phase",type=string
// +kubebuilder:printcolumn:JSONPath=".metadata.creationTimestamp",name="Age",type=date

// TenantConnection is a kubeconfig a Platform Mesh instance delivered for one
// of its Connections.
type TenantConnection struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec defines the desired state of TenantConnection.
	// +required
	Spec TenantConnectionSpec `json:"spec"`

	// status defines the observed state of TenantConnection.
	// +optional
	Status TenantConnectionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// TenantConnectionList contains a list of TenantConnection.
type TenantConnectionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []TenantConnection `json:"items"`
}

func (t *TenantConnection) GetConditions() []metav1.Condition {
	return t.Status.Conditions
}

func (t *TenantConnection) SetConditions(conditions []metav1.Condition) {
	t.Status.Conditions = conditions
}
