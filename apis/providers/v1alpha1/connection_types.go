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

// Condition types on Connection.
const (
	// ConnectionConditionValid indicates whether local state is valid.
	ConnectionConditionValid = "Valid"

	// ConnectionConditionKubeconfigDelivered indicates whether the last
	// delivery of the ServiceAccount's kubeconfig to the remote side
	// succeeded. provider-operator re-delivers periodically, so this
	// reflects the last attempt, which also repairs a remote copy whose
	// token has lapsed.
	ConnectionConditionKubeconfigDelivered = "KubeconfigDelivered"
)

// Reasons for the Valid condition.
const (
	// ConnectionValidReason is set when the spec validated and the
	// registration-token Secret resolved; the operator will attempt the
	// delivery.
	ConnectionValidReason = "Valid"

	// ConnectionRegistrationTokenSecretMissingReason is set when the
	// Secret named by spec.registrationTokenSecretRef is missing or lacks
	// the expected key.
	ConnectionRegistrationTokenSecretMissingReason = "RegistrationTokenSecretMissing"

	// ConnectionInvalidRegistrationTokenReason is set when the Secret's
	// token value does not parse as a valid registration token.
	ConnectionInvalidRegistrationTokenReason = "InvalidRegistrationToken"
)

// Reasons for the KubeconfigDelivered condition.
const (
	// ConnectionHandshakeSucceededReason is set on the
	// KubeconfigDelivered condition after a successful delivery.
	ConnectionHandshakeSucceededReason = "HandshakeSucceeded"

	// ConnectionServerUnreachableReason is set when provider-operator
	// cannot dial the remote providers agent server (TLS, DNS, network),
	// or something other than the remote providers agent server
	// answered (e.g. an ingress error page).
	ConnectionServerUnreachableReason = "ServerUnreachable"

	// ConnectionRegistrationTokenRejectedReason is set when the remote
	// providers agent server does not accept the registration token: it
	// does not know it (rotated, Tenant offboarded, issued by another
	// provider) or the credential derived from it does not verify. Get a
	// current token from the provider.
	ConnectionRegistrationTokenRejectedReason = "RegistrationTokenRejected"

	// ConnectionHandshakeRejectedReason is set when the remote providers
	// agent server rejected the delivery for another reason (clock skew,
	// malformed request, an error on the provider's side). The message
	// carries the server's reason and the request ID to quote to the
	// provider.
	ConnectionHandshakeRejectedReason = "HandshakeRejected"

	// ConnectionSATokenPendingReason indicates the k8s SA-token
	// controller has not yet populated the SA-token Secret.
	ConnectionSATokenPendingReason = "SATokenPending"

	// ConnectionUnsupportedProtocolVersionReason is set when the
	// /versions probe returned a list of handshake versions that
	// share no overlap with the versions this operator supports.
	ConnectionUnsupportedProtocolVersionReason = "UnsupportedProtocolVersion"
)

// RegistrationTokenSecretRef references a Secret in the same namespace as
// the Connection containing the pmrt1 registration token.
type RegistrationTokenSecretRef struct {
	// name is the name of the Secret.
	// +required
	Name string `json:"name"`

	// key is the key within the Secret data holding the registration
	// token. Defaults to "registrationToken".
	// +kubebuilder:default=registrationToken
	// +optional
	Key string `json:"key,omitempty"`
}

type ConnectionSpec struct {
	// serviceAccountRef references the ServiceAccount, in the same
	// namespace as this Connection. The JWT token for this ServiceAccount
	// is delivered to the remote provider's cluster in the /connect
	// request body.
	// +required
	ServiceAccountRef corev1.LocalObjectReference `json:"serviceAccountRef"`

	// url is the base URL of the remote providers agent server. The
	// versioned /connect path and the /versions probe path are appended
	// to it.
	// +required
	URL string `json:"url"`

	// registrationTokenSecretRef references a Secret in the same namespace
	// as the Connection containing the registration token string.
	// +required
	RegistrationTokenSecretRef RegistrationTokenSecretRef `json:"registrationTokenSecretRef"`

	// caBundle is an optional PEM-encoded CA bundle used to verify the
	// remote providers agent server's TLS certificate. When empty, system
	// CAs are used.
	// +optional
	CABundle string `json:"caBundle,omitempty"`
}

// ConnectionStatus defines the observed state of Connection.
type ConnectionStatus struct {
	// conditions represent the current state of the Connection.
	//
	// Known condition types are:
	//   - "Valid": spec validated and the registration token resolved.
	//   - "KubeconfigDelivered": the /connect handshake delivered the
	//     kubeconfig to the remote side.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// observedGeneration is the last generation reconciled by
	// provider-operator.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='KubeconfigDelivered')].status",name="Delivered",type=string
// +kubebuilder:printcolumn:JSONPath=".status.conditions[?(@.type=='KubeconfigDelivered')].reason",name="Reason",type=string,priority=1
// +kubebuilder:printcolumn:JSONPath=".spec.url",name="URL",type=string,priority=1
// +kubebuilder:printcolumn:JSONPath=".metadata.creationTimestamp",name="Age",type=date

// Connection is the PM-side view of a connection to a remote Provider's
// cluster. It is created in the Provider Workspace by the provider
// reconciler on a successful ProviderConnectionRequest and consumed by
// provider-operator, which runs the /connect handshake once and marks
// the Connection KubeconfigDelivered.
//
// Connection is torn down with the Provider Workspace on Provider
// deletion.
type Connection struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is standard object metadata.
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// spec defines the desired state of Connection.
	// +required
	Spec ConnectionSpec `json:"spec"`

	// status defines the observed state of Connection.
	// +optional
	Status ConnectionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ConnectionList contains a list of Connection.
type ConnectionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Connection `json:"items"`
}

func (c *Connection) GetConditions() []metav1.Condition {
	return c.Status.Conditions
}

func (c *Connection) SetConditions(conditions []metav1.Condition) {
	c.Status.Conditions = conditions
}
