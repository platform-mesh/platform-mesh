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
	// ConnectionConditionValid reports whether the Connection's url and
	// registration token are usable.
	ConnectionConditionValid = "Valid"

	// ConnectionConditionKubeconfigDelivered reports whether the last
	// delivery of the kubeconfig succeeded. The kubeconfig is delivered
	// again every 30 minutes.
	ConnectionConditionKubeconfigDelivered = "KubeconfigDelivered"

	// ConnectionConditionTokenRenewalAllowed reports whether the ServiceAccount
	// may create tokens for itself. The provider needs this to renew its
	// token. Delivery does not depend on it.
	ConnectionConditionTokenRenewalAllowed = "TokenRenewalAllowed"
)

// Reasons for the TokenRenewalAllowed condition.
const (
	// ConnectionTokenRequestAllowedReason is set when the ServiceAccount may
	// create tokens for itself.
	ConnectionTokenRequestAllowedReason = "TokenRequestAllowed"

	// ConnectionTokenRequestForbiddenReason is set when the ServiceAccount may
	// not create tokens for itself.
	ConnectionTokenRequestForbiddenReason = "TokenRequestForbidden"

	// ConnectionTokenRenewalCheckFailedReason is set when the permission could
	// not be checked.
	ConnectionTokenRenewalCheckFailedReason = "CheckFailed"
)

// Reasons for the Valid condition.
const (
	// ConnectionValidReason is set when the url and registration token are
	// usable.
	ConnectionValidReason = "Valid"

	// ConnectionRegistrationTokenSecretMissingReason is set when the
	// Secret named by spec.registrationTokenSecretRef is missing or lacks
	// the expected key.
	ConnectionRegistrationTokenSecretMissingReason = "RegistrationTokenSecretMissing"

	// ConnectionInvalidRegistrationTokenReason is set when the Secret's
	// token value does not parse as a valid registration token.
	ConnectionInvalidRegistrationTokenReason = "InvalidRegistrationToken"

	// ConnectionInvalidURLReason is set when spec.url is not an https URL.
	ConnectionInvalidURLReason = "InvalidURL"
)

// Reasons for the KubeconfigDelivered condition.
const (
	// ConnectionHandshakeSucceededReason is set after a successful delivery.
	ConnectionHandshakeSucceededReason = "HandshakeSucceeded"

	// ConnectionServerUnreachableReason is set when provider-operator
	// cannot reach the remote providers agent server (TLS, DNS, network),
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

	// ConnectionServiceAccountNotFoundReason is set when the ServiceAccount
	// named by spec.serviceAccountRef does not exist.
	ConnectionServiceAccountNotFoundReason = "ServiceAccountNotFound"

	// ConnectionKCPCAPendingReason is set while kcp has not published its root
	// CA in the Connection's namespace.
	ConnectionKCPCAPendingReason = "KCPCAPending"

	// ConnectionSATokenPendingReason is set while the ServiceAccount's token
	// Secret has no token yet.
	ConnectionSATokenPendingReason = "SATokenPending"

	// ConnectionUnsupportedProtocolVersionReason is set when the agent server
	// supports none of the protocol versions provider-operator supports.
	ConnectionUnsupportedProtocolVersionReason = "UnsupportedProtocolVersion"
)

// RegistrationTokenSecretRef references a Secret in the same namespace as
// the Connection holding the registration token.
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
	// namespace as this Connection. A kubeconfig with a token for this
	// ServiceAccount is delivered to the remote provider's cluster. Anyone who
	// may create a Connection can therefore get a token for any ServiceAccount
	// in its namespace sent to a URL of their choice.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="serviceAccountRef is immutable"
	// +required
	ServiceAccountRef corev1.LocalObjectReference `json:"serviceAccountRef"`

	// url is the https base URL of the remote providers agent server.
	// +kubebuilder:validation:XValidation:rule="isURL(self) && url(self).getScheme() == 'https'",message="url must be an https URL"
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="url is immutable"
	// +required
	URL string `json:"url"`

	// registrationTokenSecretRef references the Secret, in the Connection's
	// namespace, that holds the registration token from the provider.
	// +required
	RegistrationTokenSecretRef RegistrationTokenSecretRef `json:"registrationTokenSecretRef"`
}

// ConnectionStatus defines the observed state of Connection.
type ConnectionStatus struct {
	// conditions represent the current state of the Connection.
	//
	// Known condition types are:
	//   - "Valid": the url and registration token are usable.
	//   - "KubeconfigDelivered": the last delivery of the kubeconfig to the
	//     remote providers agent server succeeded.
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

// Connection delivers a kubeconfig for a ServiceAccount to a remote
// provider's cluster.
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
