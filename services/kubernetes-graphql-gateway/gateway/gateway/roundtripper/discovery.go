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

package roundtripper

import (
	"net/http"
	"slices"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/log"
)

// DiscoveryHandler handles Kubernetes discovery requests using admin credentials.
//
// Only requests whose path, relative to the cluster's configured base path,
// is exactly a discovery endpoint are handled. The classification is anchored
// at the trusted base path and never searches caller-influenced segments
// (resource or namespace names) for an API root: a resource named "api" or a
// namespace named "openapi" must keep using the caller's credentials.
type DiscoveryHandler struct {
	adminRT  http.RoundTripper
	basePath string
}

// NewDiscoveryHandler creates a handler for Kubernetes discovery requests.
// basePath is the path component of the cluster host (e.g. "/clusters/root:org"
// or "" for a plain API server) that the client prepends to every request.
func NewDiscoveryHandler(adminRT http.RoundTripper, basePath string) *DiscoveryHandler {
	return &DiscoveryHandler{adminRT: adminRT, basePath: strings.TrimRight(basePath, "/")}
}

// RoundTrip implements union.Handler.
func (h *DiscoveryHandler) RoundTrip(req *http.Request) (*http.Response, bool, error) {
	if !isDiscoveryRequest(req, h.basePath) {
		return nil, false, nil
	}

	logger := log.FromContext(req.Context())
	logger.V(4).WithValues("path", req.URL.Path).Info("Discovery request detected, allowing with admin credentials")

	resp, err := h.adminRT.RoundTrip(req)
	return resp, true, err
}

// isDiscoveryRequest reports whether req targets a Kubernetes discovery
// endpoint directly below basePath. Accepted (relative) paths:
//
//	/api, /api/{version}
//	/apis, /apis/{group}, /apis/{group}/{version}
//	/openapi/v2, /openapi/v3,
//	/openapi/v3/api/{version}, /openapi/v3/apis/{group}/{version}
func isDiscoveryRequest(req *http.Request, basePath string) bool {
	if req.Method != http.MethodGet {
		return false
	}

	path := req.URL.Path
	if basePath != "" {
		if path != basePath && !strings.HasPrefix(path, basePath+"/") {
			return false
		}
		path = strings.TrimPrefix(path, basePath)
	}

	path = strings.Trim(path, "/")
	if path == "" {
		return false
	}
	parts := strings.Split(path, "/")
	if slices.Contains(parts, "") {
		return false // reject "//" and similar non-canonical paths
	}

	switch parts[0] {
	case "api":
		return len(parts) <= 2
	case "apis":
		return len(parts) <= 3
	case "openapi":
		if len(parts) < 2 {
			return false
		}
		switch parts[1] {
		case "v2":
			return len(parts) == 2
		case "v3":
			rest := parts[2:]
			switch {
			case len(rest) == 0:
				return true
			case rest[0] == "api":
				return len(rest) == 2
			case rest[0] == "apis":
				return len(rest) == 3
			}
		}
		return false
	default:
		return false
	}
}
