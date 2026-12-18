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
	lifecycleapi "go.platform-mesh.io/golang-commons/controller/lifecycle/api"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// BindingsExportName is the APIExport a workspace binds to have its
	// APIBindings managed by APIBindingRules. It lives in
	// root:platform-mesh-system.
	BindingsExportName = "bindings.core.platform-mesh.io"

	// BindingsWorkspaceTypeName is the WorkspaceType in root whose
	// initializer holds a new workspace until its required APIBindings are
	// bound. Types whose workspaces are managed extend it.
	BindingsWorkspaceTypeName = "bindings"

	// ManagedBindingLabel marks an APIBinding that an APIBindingRule asked
	// for.
	ManagedBindingLabel = "bindings.core.platform-mesh.io/managed"

	// BindingRulesAnnotation is set on a managed APIBinding to the names of
	// the APIBindingRules that ask for it, sorted and separated by commas.
	BindingRulesAnnotation = "bindings.core.platform-mesh.io/rules"

	// StaleBindingAnnotation is set to "true" on a managed APIBinding that no
	// APIBindingRule asks for any more. The binding is left in place:
	// deleting it would delete the objects of its APIs.
	StaleBindingAnnotation = "bindings.core.platform-mesh.io/stale"

	// APIBindingRuleValid is the condition of an APIBindingRule that says
	// whether the rule can be applied.
	APIBindingRuleValid = "Valid"

	// APIBindingRuleExportsFound is the condition of an APIBindingRule that
	// says whether the APIExports it names exist.
	APIBindingRuleExportsFound = "ExportsFound"
)

// ExportReference names an APIExport by the path of its workspace and its
// name.
type ExportReference struct {
	// name is the name of the APIExport.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// path is the path of the workspace of the APIExport, such as
	// "root:platform-mesh-system".
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Path string `json:"path"`
}

// WorkspaceSelectorTerm selects workspaces. The fields that are set are
// ANDed; a term with no field set selects nothing.
type WorkspaceSelectorTerm struct {
	// workspaceTypes selects workspaces of one of these types, or of a type
	// that extends one of them, transitively.
	//
	// +optional
	WorkspaceTypes []WorkspaceTypeReference `json:"workspaceTypes,omitempty"`

	// paths selects workspaces by their path. "root:orgs" is that workspace,
	// "root:providers:*" its direct children and "root:providers:**" every
	// workspace below it.
	//
	// +optional
	Paths []string `json:"paths,omitempty"`

	// labelSelector selects workspaces by the labels of their APIBinding of
	// bindings.core.platform-mesh.io. Whoever can write APIBindings in a
	// workspace can set them: do not select by label for an APIExport the
	// users of the workspace must not be able to bind.
	//
	// +optional
	LabelSelector *metav1.LabelSelector `json:"labelSelector,omitempty"`
}

// ClaimsPolicy says which permission claims of an APIExport a managed
// APIBinding accepts.
//
// +kubebuilder:validation:Enum=AcceptAll;Listed
type ClaimsPolicy string

const (
	// ClaimsPolicyAcceptAll accepts every permission claim of the APIExport
	// and follows the export when it adds claims.
	ClaimsPolicyAcceptAll ClaimsPolicy = "AcceptAll"
	// ClaimsPolicyListed accepts exactly the listed claims and leaves every
	// other claim as it is.
	ClaimsPolicyListed ClaimsPolicy = "Listed"
)

// PermissionClaim is a permission claim of an APIExport that a managed
// APIBinding accepts, for all objects of the resource.
type PermissionClaim struct {
	// group is the API group of the claimed resource; empty for the core
	// group.
	//
	// +optional
	Group string `json:"group,omitempty"`

	// resource is the claimed resource, such as "apibindings".
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Resource string `json:"resource"`

	// identityHash is the identity of the APIExport that serves the claimed
	// resource; empty for resources built into kcp. When it is empty and the
	// claim of the APIExport has one, the claim of the export is used.
	//
	// +optional
	IdentityHash string `json:"identityHash,omitempty"`

	// verbs are the accepted verbs. Empty accepts the verbs the APIExport
	// claims.
	//
	// +optional
	Verbs []string `json:"verbs,omitempty"`
}

// ClaimsAcceptance says which permission claims a managed APIBinding
// accepts.
//
// +kubebuilder:validation:XValidation:rule="self.policy == 'Listed' || !has(self.claims) || size(self.claims) == 0",message="claims may only be set with policy Listed"
type ClaimsAcceptance struct {
	// policy is AcceptAll or Listed.
	//
	// +kubebuilder:default=AcceptAll
	// +optional
	Policy ClaimsPolicy `json:"policy,omitempty"`

	// claims are the accepted claims of policy Listed.
	//
	// +optional
	Claims []PermissionClaim `json:"claims,omitempty"`
}

// RuleBinding is one APIExport the selected workspaces bind.
type RuleBinding struct {
	// export is the APIExport to bind.
	//
	// +kubebuilder:validation:Required
	Export ExportReference `json:"export"`

	// permissionClaims says which permission claims of the export the
	// APIBinding accepts. Default: all of them.
	//
	// +optional
	PermissionClaims ClaimsAcceptance `json:"permissionClaims,omitempty"`

	// replaces names APIExports whose APIBindings this one succeeds. Once
	// the APIBinding of export is there, the APIBindings of the replaced
	// exports are deleted with deletionPolicy WaitForSuccessor, so that kcp
	// hands their objects over before it lets them go.
	//
	// +optional
	Replaces []ExportReference `json:"replaces,omitempty"`
}

// APIBindingRuleSpec says which workspaces bind which APIExports.
type APIBindingRuleSpec struct {
	// selector selects the workspaces of the rule. The terms are ORed; a
	// rule without terms selects nothing. Only workspaces that bind
	// bindings.core.platform-mesh.io are considered.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	Selector []WorkspaceSelectorTerm `json:"selector"`

	// bindings are the APIExports every selected workspace binds.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinItems=1
	Bindings []RuleBinding `json:"bindings"`

	// required holds a new workspace in Initializing until the bindings are
	// bound.
	//
	// +optional
	Required bool `json:"required,omitempty"`
}

// APIBindingRuleStatus is the observed state of an APIBindingRule.
type APIBindingRuleStatus struct {
	// conditions of the rule. Valid says whether the rule can be applied,
	// ExportsFound whether the APIExports it names exist.
	//
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Required",type=boolean,JSONPath=".spec.required"
// +kubebuilder:printcolumn:name="Valid",type=string,JSONPath=".status.conditions[?(@.type=='Valid')].status"
// +kubebuilder:printcolumn:name="ExportsFound",type=string,JSONPath=".status.conditions[?(@.type=='ExportsFound')].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// APIBindingRule makes the workspaces it selects bind APIExports. Rules are
// read from root:platform-mesh-system and apply to every workspace that
// binds bindings.core.platform-mesh.io, the ones that exist as well as new
// ones.
type APIBindingRule struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   APIBindingRuleSpec   `json:"spec,omitempty"`
	Status APIBindingRuleStatus `json:"status,omitempty"`
}

// GetConditions implements lifecycle.RuntimeObjectConditions.
func (in *APIBindingRule) GetConditions() []metav1.Condition {
	return in.Status.Conditions
}

// SetConditions implements lifecycle.RuntimeObjectConditions.
func (in *APIBindingRule) SetConditions(conditions []metav1.Condition) {
	in.Status.Conditions = conditions
}

var _ lifecycleapi.RuntimeObjectConditions = &APIBindingRule{}

// +kubebuilder:object:root=true

// APIBindingRuleList contains a list of APIBindingRule.
type APIBindingRuleList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []APIBindingRule `json:"items"`
}
