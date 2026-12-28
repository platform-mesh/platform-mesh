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

// ExternalResourceSpec identifies the logical type of an external entity.
type ExternalResourceSpec struct {
	// ResourceType maps to the type declared in the provider's AuthorizationModel.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="resourceType is immutable"
	ResourceType ExternalResourceType `json:"resourceType"`
}

// ExternalResourceType is a logical GroupKind; it does not need a Kubernetes API.
type ExternalResourceType struct {
	// Group identifies the provider type outside internal and Kubernetes domains.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="!self.matches('(?i)(^|[._])(platform-mesh|kcp|k8s)[._]io$')",message="internal and Kubernetes API groups are reserved"
	Group string `json:"group"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:XValidation:rule="!self.matches('(?i)(platform-mesh|kcp|k8s)')",message="internal and Kubernetes type names are reserved"
	Kind string `json:"kind"`
}

// ExternalResourceStatus records the OpenFGA cleanup context.
type ExternalResourceStatus struct {
	// StoreID identifies the OpenFGA store whose grants must be removed on deletion.
	// +optional
	StoreID string `json:"storeID,omitempty"`

	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.spec.resourceType.group`
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.resourceType.kind`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`

// ExternalResource represents an external entity using a native Kubernetes authorization identity.
type ExternalResource struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              ExternalResourceSpec `json:"spec"`
	// +optional
	Status ExternalResourceStatus `json:"status,omitempty"`
}

func (in *ExternalResource) GetConditions() []metav1.Condition { return in.Status.Conditions }
func (in *ExternalResource) SetConditions(conditions []metav1.Condition) {
	in.Status.Conditions = conditions
}

// +kubebuilder:object:root=true

// ExternalResourceList contains ExternalResource objects.
type ExternalResourceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ExternalResource `json:"items"`
}
