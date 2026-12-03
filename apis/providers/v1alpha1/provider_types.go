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

// Deprecated: Provider phases are replaced by conditions, see ProviderConditionReady.
// provider-operator does not set status.phase. The constants are removed together with
// platform-mesh-operator's Provider controller.
const (
	ProviderPhasePending                = "Pending"
	ProviderPhaseProvisioningWorkspace  = "ProvisioningWorkspace"
	ProviderPhaseProvisioningKubeconfig = "ProvisioningKubeconfig"
	ProviderPhaseReady                  = "Ready"
	ProviderPhaseDeleting               = "Deleting"
)

// Provider condition types.
const (
	// ProviderConditionReady is True when the provider workspace exists and the kubeconfig
	// Secret holds a valid token for it. It summarizes the other conditions.
	ProviderConditionReady = "Ready"

	// ProviderConditionWorkspaceReady is True when the provider workspace under
	// root:providers exists and is Ready.
	ProviderConditionWorkspaceReady = "WorkspaceReady"

	// ProviderConditionKubeconfigReady is True when the Secret referenced by
	// status.providerKubeconfigSecretRef holds a kubeconfig with an unexpired token for
	// the provider workspace.
	ProviderConditionKubeconfigReady = "KubeconfigReady"
)

// Provider condition reasons.
const (
	// ProviderReadyReason: Ready is True.
	ProviderReadyReason = "Ready"
	// ProviderNotReadyReason: Ready is False because another condition is not True.
	ProviderNotReadyReason = "NotReady"
	// ProviderDeletingReason: the Provider is being deleted and its resources are removed.
	ProviderDeletingReason = "Deleting"

	// ProviderWorkspaceProvisioningReason: the provider workspace exists but is not Ready yet.
	ProviderWorkspaceProvisioningReason = "WorkspaceProvisioning"
	// ProviderWorkspaceFailedReason: the provider workspace could not be created or read.
	ProviderWorkspaceFailedReason = "WorkspaceFailed"

	// ProviderKubeconfigIssuedReason: the kubeconfig Secret holds a valid token.
	ProviderKubeconfigIssuedReason = "KubeconfigIssued"
	// ProviderKubeconfigPendingReason: the kubeconfig waits for the provider workspace or its root CA.
	ProviderKubeconfigPendingReason = "KubeconfigPending"
	// ProviderKubeconfigFailedReason: the ServiceAccount, its RBAC, its token or the
	// kubeconfig Secret could not be written.
	ProviderKubeconfigFailedReason = "KubeconfigFailed"
)

// ProviderSpec defines the desired state of Provider.
// Provider is a kcp-level resource that handles kcp-side bootstrap only
// (Workspace, ServiceAccount, RBAC, kubeconfig Secret). It has no runtime-side effects.
type ProviderSpec struct {
	// providerKubeconfigSecret is a Secret specification used to store
	// the provider's kubeconfig. This is the admin kubeconfig that provider controllers
	// can use to access the workspace in :root:providers:<WS name>.
	// If not provided, a default of Namespace:default, Name:<Provider.Name>-provider-kubeconfig,
	// Key:kubeconfig is used.
	//
	// +optional
	ProviderKubeconfigSecret *KubeconfigSecretSpec `json:"providerKubeconfigSecret,omitempty"`

	// hostOverride overrides the kcp front-proxy host written into the
	// generated kubeconfig Secret. Optional; defaults to the operator-configured
	// front-proxy URL.
	// +optional
	HostOverride string `json:"hostOverride,omitempty"`
}

// KubeconfigSecretSpec describes a Secret and the key with kubeconfig YAML content.
type KubeconfigSecretSpec struct {
	// name is the name of the Secret.
	Name string `json:"name"`

	// namespace is the namespace of the Secret.
	Namespace string `json:"namespace"`

	// key is the key in data map where the kubeconfig YAML content is stored.
	Key string `json:"key"`
}

// ProviderStatus defines the observed state of Provider.
type ProviderStatus struct {
	// phase is not set by provider-operator; read the Ready condition instead.
	//
	// Deprecated: replaced by conditions. Removed together with platform-mesh-operator's
	// Provider controller.
	// +optional
	Phase string `json:"phase,omitempty"`

	// providerKubeconfigSecretRef points to the Secret that contains
	// the scoped kubeconfig for the provider workspace.
	// +optional
	ProviderKubeconfigSecretRef *corev1.SecretReference `json:"providerKubeconfigSecretRef,omitempty"`

	// conditions represent the current state of the Provider resource.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// observedGeneration is the last generation reconciled by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='Ready')].status",name="Ready",type=string,description="Whether the provider workspace and its kubeconfig are ready"
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='Ready')].reason",name="Reason",type=string,description="Why the Provider is (not) ready"
// +kubebuilder:printcolumn:JSONPath=".status.providerKubeconfigSecretRef.name",name="KubeconfigSecret",type=string,description="Name of the generated kubeconfig Secret"
// +kubebuilder:printcolumn:JSONPath=".metadata.creationTimestamp",name="Age",type=date

// Provider is the Schema for the providers API.
// It is a kcp-level resource that bootstraps provider RBAC and credentials.
type Provider struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec defines the desired state of Provider
	// +required
	Spec ProviderSpec `json:"spec"`

	// status defines the observed state of Provider
	// +optional
	Status ProviderStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ProviderList contains a list of Provider
type ProviderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Provider `json:"items"`
}

func (i *Provider) GetConditions() []metav1.Condition {
	return i.Status.Conditions
}

func (i *Provider) SetConditions(conditions []metav1.Condition) {
	i.Status.Conditions = conditions
}
