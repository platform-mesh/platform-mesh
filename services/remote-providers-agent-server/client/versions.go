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

package client

import "net/url"

// Handshake protocol versions. Baked into the URL path (e.g.
// /v1/connections/{connectionID}) and advertised by the /versions
// probe. Per-version message types live in the corresponding vN
// subpackage.
const (
	V1 = "v1"
)

// VersionsPath is the unauthenticated endpoint served alongside the
// versioned connection endpoints. It returns which handshake versions
// this remote providers agent server speaks so the PM-side operator
// can pick the highest mutually-supported version.
const VersionsPath = "/versions"

// ConnectionsPath is the collection path for a given version, e.g.
// ConnectionsPath(V1) returns "/v1/connections/". The server mounts
// "PUT" and "DELETE" on ConnectionsPath(version) + "{connectionID}".
func ConnectionsPath(version string) string {
	return "/" + version + "/connections/"
}

// ConnectionPath is the path of one PM-side Connection on the remote
// providers agent server, e.g. ConnectionPath(V1, uid) returns
// "/v1/connections/<uid>". PUT delivers or updates the Connection's
// kubeconfig; DELETE removes it. Both are idempotent. The path,
// without any deployment prefix, is what call credentials are bound to.
func ConnectionPath(version, connectionID string) string {
	return ConnectionsPath(version) + url.PathEscape(connectionID)
}

// SupportedVersions is the set of handshake versions this build of the
// protocol library understands, newest first. Both the remote providers
// agent server and the PM-side operator import this list: the server mounts a handler
// per entry, the operator picks the highest entry the server also
// lists via the /versions probe.
var SupportedVersions = []string{V1}

// VersionsResponse is the JSON shape returned by VersionsPath.
type VersionsResponse struct {
	// Versions is the set of handshake protocol versions this
	// endpoint accepts, in server preference order (newest first).
	Versions []string `json:"versions"`
}
