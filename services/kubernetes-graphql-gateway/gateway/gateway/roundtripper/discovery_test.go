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
	"testing"
)

func TestIsDiscoveryRequest(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		basePath string
		path     string
		expected bool
	}{
		// Plain Kubernetes API paths
		{name: "api root", method: http.MethodGet, path: "/api", expected: true},
		{name: "apis root", method: http.MethodGet, path: "/apis", expected: true},
		{name: "api version", method: http.MethodGet, path: "/api/v1", expected: true},
		{name: "api group", method: http.MethodGet, path: "/apis/apps", expected: true},
		{name: "api group version", method: http.MethodGet, path: "/apis/apps/v1", expected: true},
		{name: "trailing slash", method: http.MethodGet, path: "/apis/apps/v1/", expected: true},

		// kcp paths: /services/{ws}/clusters/{cl}/...
		{name: "kcp services api", method: http.MethodGet, basePath: "/services/ws/clusters/cl", path: "/services/ws/clusters/cl/api", expected: true},
		{name: "kcp services api version", method: http.MethodGet, basePath: "/services/ws/clusters/cl", path: "/services/ws/clusters/cl/api/v1", expected: true},
		{name: "kcp services apis group", method: http.MethodGet, basePath: "/services/ws/clusters/cl", path: "/services/ws/clusters/cl/apis/apps", expected: true},
		{name: "kcp services apis group version", method: http.MethodGet, basePath: "/services/ws/clusters/cl", path: "/services/ws/clusters/cl/apis/apps/v1", expected: true},

		// kcp paths: /clusters/{cl}/...
		{name: "kcp clusters api", method: http.MethodGet, basePath: "/clusters/cl", path: "/clusters/cl/api", expected: true},
		{name: "kcp clusters api version", method: http.MethodGet, basePath: "/clusters/cl", path: "/clusters/cl/api/v1", expected: true},
		{name: "kcp clusters apis group", method: http.MethodGet, basePath: "/clusters/cl", path: "/clusters/cl/apis/apps", expected: true},
		{name: "kcp base path with trailing slash", method: http.MethodGet, basePath: "/clusters/cl/", path: "/clusters/cl/api", expected: true},

		// Custom virtual workspace paths
		{name: "custom vw prefix api", method: http.MethodGet, basePath: "/tenants/t1/proxy", path: "/tenants/t1/proxy/api", expected: true},
		{name: "custom vw prefix apis", method: http.MethodGet, basePath: "/tenants/t1/proxy", path: "/tenants/t1/proxy/apis/apps/v1", expected: true},
		{name: "deep prefix api", method: http.MethodGet, basePath: "/a/b/c/d", path: "/a/b/c/d/api/v1", expected: true},

		// OpenAPI discovery
		{name: "openapi v2", method: http.MethodGet, path: "/openapi/v2", expected: true},
		{name: "openapi v3", method: http.MethodGet, path: "/openapi/v3", expected: true},
		{name: "openapi v3 core", method: http.MethodGet, path: "/openapi/v3/api/v1", expected: true},
		{name: "openapi v3 group", method: http.MethodGet, path: "/openapi/v3/apis/apps/v1", expected: true},
		{name: "openapi with prefix", method: http.MethodGet, basePath: "/services/ws/clusters/cl", path: "/services/ws/clusters/cl/openapi/v2", expected: true},
		{name: "openapi unknown version", method: http.MethodGet, path: "/openapi/v9", expected: false},
		{name: "openapi root", method: http.MethodGet, path: "/openapi", expected: false},
		{name: "openapi v3 extra segments", method: http.MethodGet, path: "/openapi/v3/apis/apps/v1/x", expected: false},

		// Prefix contains literal "api" segment — handled by the trusted base path
		{name: "prefix api segment discovery", method: http.MethodGet, basePath: "/services/api/clusters/cl", path: "/services/api/clusters/cl/api/v1", expected: true},
		{name: "prefix api segment resource", method: http.MethodGet, basePath: "/services/api/clusters/cl", path: "/services/api/clusters/cl/api/v1/pods", expected: false},
		{name: "prefix apis segment discovery", method: http.MethodGet, basePath: "/prefix/apis/proxy", path: "/prefix/apis/proxy/apis/apps", expected: true},

		// Resource paths whose caller-controlled names look like API roots
		// must never be classified as discovery (security regression tests).
		{name: "secret named api", method: http.MethodGet, path: "/api/v1/namespaces/customer/secrets/api", expected: false},
		{name: "secret named apis", method: http.MethodGet, path: "/api/v1/namespaces/customer/secrets/apis", expected: false},
		{name: "secret named openapi", method: http.MethodGet, path: "/api/v1/namespaces/customer/secrets/openapi", expected: false},
		{name: "namespace named openapi", method: http.MethodGet, path: "/api/v1/namespaces/openapi", expected: false},
		{name: "secrets in namespace openapi", method: http.MethodGet, path: "/api/v1/namespaces/openapi/secrets", expected: false},
		{name: "secret in namespace openapi", method: http.MethodGet, path: "/api/v1/namespaces/openapi/secrets/credentials", expected: false},
		{name: "namespace named api with openapi v2", method: http.MethodGet, path: "/api/v1/namespaces/api/openapi/v2", expected: false},
		{name: "kcp cluster-scoped named apis", method: http.MethodGet, basePath: "/clusters/root:org", path: "/clusters/root:org/apis/core.platform-mesh.io/v1alpha1/accounts/apis", expected: false},
		{name: "kcp configmap named api", method: http.MethodGet, basePath: "/clusters/root:org", path: "/clusters/root:org/api/v1/namespaces/default/configmaps/api", expected: false},
		{name: "grouped resource named openapi", method: http.MethodGet, path: "/apis/apps/v1/namespaces/ns/deployments/openapi", expected: false},
		{name: "watch on resource named api", method: http.MethodGet, path: "/api/v1/namespaces/ns/configmaps/api?watch=true", expected: false},

		// Paths outside the trusted base path
		{name: "missing base path", method: http.MethodGet, basePath: "/clusters/cl", path: "/api/v1", expected: false},
		{name: "other cluster base path", method: http.MethodGet, basePath: "/clusters/cl", path: "/clusters/other/api", expected: false},
		{name: "base path prefix only", method: http.MethodGet, basePath: "/clusters/cl", path: "/clusters/clx/api", expected: false},
		{name: "empty segment", method: http.MethodGet, path: "/apis//v1", expected: false},

		// Non-discovery requests
		{name: "resource path", method: http.MethodGet, path: "/api/v1/namespaces", expected: false},
		{name: "resource list", method: http.MethodGet, path: "/api/v1/pods", expected: false},
		{name: "custom resource", method: http.MethodGet, path: "/apis/apps/v1/deployments", expected: false},
		{name: "post method", method: http.MethodPost, path: "/api", expected: false},
		{name: "empty path", method: http.MethodGet, path: "/", expected: false},
		{name: "base path only", method: http.MethodGet, basePath: "/clusters/cl", path: "/clusters/cl", expected: false},
		{name: "non-api path", method: http.MethodGet, path: "/healthz", expected: false},
		{name: "metrics path", method: http.MethodGet, path: "/metrics", expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, "https://example.com"+tt.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			h := NewDiscoveryHandler(nil, tt.basePath)
			got := isDiscoveryRequest(req, h.basePath)
			if got != tt.expected {
				t.Errorf("isDiscoveryRequest(%s %s, base %q) = %v, want %v", tt.method, tt.path, tt.basePath, got, tt.expected)
			}
		})
	}
}
