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

package graphql

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/graphql-go/handler"
)

// subscriptionParams is the JSON body accepted by HandleSubscription.
type subscriptionParams struct {
	Query         string         `json:"query"`
	OperationName string         `json:"operationName"`
	Variables     map[string]any `json:"variables"`
}

// IsSubscriptionRequest reports whether r is served by HandleSubscription
// (Server-Sent Events) rather than by the graphql-go HTTP handler.
func IsSubscriptionRequest(r *http.Request) bool {
	return r.Header.Get("Accept") == "text/event-stream"
}

// ExecutedQuery returns the GraphQL document that will actually be executed
// for r, using exactly the same parsing logic as the executor that serves it:
// HandleSubscription for SSE requests, graphql-go/handler otherwise (URL query
// parameters, application/json, application/graphql and form bodies).
//
// Validating this value — rather than an independently parsed representation
// of the request — guarantees that limits apply to the operation that runs.
// The request body is buffered and restored, so r can still be served.
// An error means the body could not be read or, for SSE, is not valid JSON;
// the executor would reject such a request as well.
func ExecutedQuery(r *http.Request) (string, error) {
	var body []byte
	if r.Body != nil && r.Body != http.NoBody {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return "", err
		}
		body = b
		r.Body = io.NopCloser(bytes.NewReader(body))
	}

	if IsSubscriptionRequest(r) {
		if len(body) == 0 {
			return "", nil
		}
		var params subscriptionParams
		// Mirror HandleSubscription: it decodes the first JSON value and
		// rejects the request if that fails.
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(&params); err != nil {
			return "", fmt.Errorf("invalid subscription request body: %w", err)
		}
		return params.Query, nil
	}

	clone := r.Clone(r.Context())
	if body != nil {
		clone.Body = io.NopCloser(bytes.NewReader(body))
	}
	return handler.NewRequestOptions(clone).Query, nil
}
