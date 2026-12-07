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
	// TenantConnectionPhaseActive means the delivered kubeconfig is being
	// maintained (SA token renewal, CA bundle rotation).
	TenantConnectionPhaseActive = "Active"

	// TenantConnectionPhaseRevoked means the current SA token has expired
	// and cannot be renewed (PM-side revocation, workspace deletion, the
	// agent being down past the token's expiry, etc.). No renewal is
	// attempted. The TenantConnection becomes Active again when PM
	// delivers a fresh kubeconfig for the same Connection.
	TenantConnectionPhaseRevoked = "Revoked"
)

// Labels the remote providers agent sets on the objects it writes.
const (
	// KubeconfigLabelKey marks every kubeconfig Secret the remote
	// providers agent writes. Clients can filter by it. Its value is
	// "true".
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
	// tenantRef references the Tenant, in the same namespace, that
	// admitted the handshake that produced this TenantConnection.
	// +required
	TenantRef corev1.LocalObjectReference `json:"tenantRef"`

	// kubeconfigSecretRef references the Secret, in the same namespace,
	// holding the delivered kubeconfig. The remote providers agent writes
	// and maintains this Secret.
	// +optional
	KubeconfigSecretRef *corev1.LocalObjectReference `json:"kubeconfigSecretRef,omitempty"`
}

// TenantConnectionStatus defines the observed state of a TenantConnection.
type TenantConnectionStatus struct {
	// phase summarises the delivered kubeconfig's lifecycle: Active or
	// Revoked.
	// +optional
	Phase string `json:"phase,omitempty"`

	// lastRefreshed is the time of the most recent successful SA-token
	// renewal against kcp. The remote providers agent's renewal loop
	// updates this after each TokenRequest; consumers treat a
	// TenantConnection whose lastRefreshed is far behind the SA-token TTL
	// as stale.
	// +optional
	LastRefreshed *metav1.Time `json:"lastRefreshed,omitempty"`

	// conditions represent the current state of the TenantConnection.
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
// +kubebuilder:printcolumn:JSONPath=".spec.tenantRef.name",name="Tenant",type=string
// +kubebuilder:printcolumn:JSONPath=".status.phase",name="Phase",type=string
// +kubebuilder:printcolumn:JSONPath=".metadata.creationTimestamp",name="Age",type=date

// TenantConnection is the ongoing binding to one PM-side Connection.
// A successful handshake against a Tenant writes the kubeconfig Secret;
// the remote providers agent then creates the TenantConnection from it,
// keeps the Secret's SA token renewed, and deletes the TenantConnection
// when PM removes the Connection.
//
// Deleting a TenantConnection or its kubeconfig Secret only resets it:
// the TenantConnection is recreated from the Secret, and the Secret by
// PM's next delivery. To cut a customer off, delete its Tenant, which removes
// the registration token PM authenticates with, and with it all of the
// Tenant's TenantConnections and kubeconfig Secrets.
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
