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

package v1

// HandshakeRequest is the JSON body the PM-side provider-operator PUTs
// to the remote providers agent server's ConnectionPath. The connection
// ID is in the path: PM uses the Connection's UID, so retries and
// re-handshakes of one Connection update the same remote state.
type HandshakeRequest struct {
	// KcpURL is the PM kcp endpoint the remote provider's cluster should
	// dial back with the delivered kubeconfig's bearer token.
	KcpURL string `json:"kcpURL"`
	// KcpCABundle is the PEM-encoded CA bundle that signs the kcp
	// endpoint's TLS cert.
	KcpCABundle string `json:"kcpCABundle"`
	// SAToken is a ServiceAccount token minted in the Provider
	// Workspace that the remote provider's cluster presents back to kcp.
	SAToken string `json:"saToken"`
}

// RequestIDHeader carries the request ID. The caller may set it; the
// server uses the caller's value if present, generates one otherwise,
// and echoes it on the response. Both sides log it, so it correlates a
// failure across PM and the provider.
const RequestIDHeader = "X-Request-Id"

// Reasons in ErrorResponse.Reason. Each one tells the caller what to do
// next; the details stay on the provider's side (logs, Tenant Events).
const (
	// ReasonUnknownToken (403): the provider does not know the
	// registration token, e.g. because it was rotated, the Tenant was
	// offboarded, or the token was issued by another provider.
	ReasonUnknownToken = "UnknownToken"

	// ReasonInvalidCredential (403): the token is known, but the call
	// credential does not verify, e.g. because the token was copied
	// incompletely.
	ReasonInvalidCredential = "InvalidCredential"

	// ReasonCredentialExpired (403): the call credential is outside the
	// accepted time window, usually due to clock skew between PM and
	// the provider.
	ReasonCredentialExpired = "CredentialExpired"

	// ReasonInvalidRequest (400): the request is malformed.
	ReasonInvalidRequest = "InvalidRequest"

	// ReasonInternalError (500): the provider failed to process the
	// request.
	ReasonInternalError = "InternalError"
)

// ErrorResponse is the JSON body of every error response
// (Content-Type: application/json). A response without it did not come
// from the remote providers agent server (e.g. an ingress error page).
type ErrorResponse struct {
	// Reason is one of the Reason* constants. Callers act on it.
	Reason string `json:"reason"`
	// Message is a human-readable explanation, fixed per Reason.
	Message string `json:"message"`
	// RequestID is the request's ID, as in RequestIDHeader.
	RequestID string `json:"requestID,omitempty"`
}

// HandshakeResponse is reserved for future use.
// At the moment the remote side sends empty 200 on success.
type HandshakeResponse struct{}
