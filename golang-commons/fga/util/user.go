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

package util

import (
	"net/url"
	"strings"
)

// userIDEncoder percent-encodes characters that OpenFGA forbids in the
// identifier portion of a user tuple ("user:<id>").
//
// OpenFGA rejects ':' (type separator) and '#' (userset relation separator)
// inside object IDs. '%' is encoded first so the mapping is injective and
// reversible with DecodeUserID. Plain email addresses without these characters
// pass through unchanged.
var userIDEncoder = strings.NewReplacer(
	"%", "%25",
	":", "%3A",
	"#", "%23",
)

// EncodeUserID returns an OpenFGA-safe identifier for a kcp/OIDC username.
func EncodeUserID(id string) string {
	return userIDEncoder.Replace(id)
}

// DecodeUserID reverses EncodeUserID. If encoded contains an invalid percent
// escape sequence it is returned unchanged.
func DecodeUserID(encoded string) string {
	if !strings.Contains(encoded, "%") {
		return encoded
	}
	decoded, err := url.PathUnescape(encoded)
	if err != nil {
		return encoded
	}
	return decoded
}

// FormatUser renders a kcp/OIDC username as an OpenFGA user tuple ("user:<id>").
func FormatUser(id string) string {
	return "user:" + EncodeUserID(id)
}
