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

// Verb is an action on an APIExport.
// +kubebuilder:validation:Enum=bind
type Verb string

// Bind is creating an APIBinding to the APIExport.
const Bind Verb = "bind"

// PolicySpec says which workspaces may do what with which APIExports.
type PolicySpec struct {
	// Subjects are the workspaces the policy applies to.
	// +kubebuilder:validation:MinItems=1
	Subjects []Subject `json:"subjects"`

	// Rules say what the subjects may do. As in RBAC, a rule only allows.
	// +kubebuilder:validation:MinItems=1
	Rules []Rule `json:"rules"`
}

// Subject names workspaces.
type Subject struct {
	// Path is the path of a workspace, for example root:orgs:acme, and names that workspace.
	// With :* at the end, root:orgs:acme:*, it also names every workspace under it.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(:[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*(:\*)?$`
	Path string `json:"path"`
}

// Rule allows a set of verbs on a set of APIExports.
type Rule struct {
	// +kubebuilder:validation:MinItems=1
	// +listType=set
	Verbs []Verb `json:"verbs"`

	// +kubebuilder:validation:MinItems=1
	Exports []ExportReference `json:"exports"`
}

// ExportReference names an APIExport.
type ExportReference struct {
	// Cluster is the logical cluster ID of the workspace that holds the APIExport.
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{0,61}[a-z0-9]$`
	Cluster string `json:"cluster"`

	// Name is the metadata.name of the APIExport.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// PolicyStatus says whether what the Policy allows is in place.
type PolicyStatus struct {
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster

// Policy lets an org admin allow the workspaces of the org to use APIExports of providers.
type Policy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   PolicySpec   `json:"spec,omitempty"`
	Status PolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// PolicyList contains a list of Policy.
type PolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Policy `json:"items"`
}
