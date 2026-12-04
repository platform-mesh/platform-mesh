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
	// and cannot be renewed (PM-side revocation, workspace deletion, etc.).
	// Reconcilers stop acting on Revoked TenantConnections — the
	// kubeconfig Secret is not updated and no further renewal is
	// attempted. Revoked is a terminal state in v1alpha1.
	TenantConnectionPhaseRevoked = "Revoked"
)

// TenantConnectionSpec defines the desired state of a TenantConnection.
type TenantConnectionSpec struct {
	// tenantRef references the Tenant, in the same namespace, that
	// admitted the /connect handshake that produced this TenantConnection.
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

// TenantConnection is the ongoing binding to one PM instance workspace,
// created by the remote providers agent on a successful /connect
// handshake against a Tenant. It references the delivered kubeconfig
// Secret, which the remote providers agent then owns and maintains.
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
