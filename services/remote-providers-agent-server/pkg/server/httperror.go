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

package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"go.platform-mesh.io/golang-commons/logger"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"
)

// publicMessages are the only error texts sent to callers, fixed per
// reason. Details go to the logs and the Tenant's Events.
var publicMessages = map[string]string{
	agentclientv1.ReasonUnknownToken: "This provider does not recognize the registration token. " +
		"It may have been rotated, the tenant offboarded, or it was issued by another provider. " +
		"Ask the provider for a current token.",
	agentclientv1.ReasonInvalidCredential: "The call credential could not be verified. " +
		"Check that the registration token was copied completely and correctly.",
	agentclientv1.ReasonCredentialExpired: "The call credential is outside the accepted time window. " +
		"Check clock synchronization between Platform Mesh and the provider.",
	agentclientv1.ReasonInvalidRequest: "The request is malformed.",
	agentclientv1.ReasonInternalError: "The provider failed to process the request. " +
		"Contact the provider and include the request ID.",
}

// httpError carries the HTTP status code, the public reason (one of
// agentclientv1.Reason*), and the internal detail, which is only logged
// and recorded on the Tenant's Events.
type httpError struct {
	code   int
	reason string
	err    error
}

func (e *httpError) Error() string {
	if e.err != nil {
		return e.reason + ": " + e.err.Error()
	}
	return e.reason
}

func (e *httpError) Unwrap() error { return e.err }

// httpErr builds an httpError. err is the internal detail and may be nil.
func httpErr(code int, reason string, err error) *httpError {
	return &httpError{code: code, reason: reason, err: err}
}

// asHTTPError returns err as an httpError, treating anything
// uncategorized as an internal error.
func asHTTPError(err error) *httpError {
	var he *httpError
	if errors.As(err, &he) {
		return he
	}
	return httpErr(http.StatusInternalServerError, agentclientv1.ReasonInternalError, err)
}

// writeError logs err and writes the ErrorResponse. Rejections are
// logged at warn level so providers see them without debug logging.
func writeError(w http.ResponseWriter, log *logger.Logger, requestID string, err error) {
	he := asHTTPError(err)
	ev := log.Warn()
	if he.code >= http.StatusInternalServerError {
		ev = log.Error()
	}
	ev.Int("code", he.code).Str("reason", he.reason).Err(he.err).Msg("request rejected")

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(he.code)
	_ = json.NewEncoder(w).Encode(agentclientv1.ErrorResponse{
		Reason:    he.reason,
		Message:   publicMessages[he.reason],
		RequestID: requestID,
	})
}

// logFromRequest returns the request-scoped logger populated by the
// shared middleware chain, falling back to the stdlib logger if the
// middleware is absent (e.g. in unit tests calling the handler directly).
func logFromRequest(r *http.Request) *logger.Logger {
	return logger.LoadLoggerFromContext(r.Context())
}
