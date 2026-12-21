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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	// MaxRelationNameLength is OpenFGA's maximum length for relation names.
	MaxRelationNameLength = 50
	relationHashLength    = 8
)

func ResolveOnParent(verb string) bool {
	return verb == "create" || verb == "list" || verb == "watch"
}

func CapGroupToRelationLength(gvr schema.GroupVersionResource, maxLength int) string {
	maxRelation := fmt.Sprintf("create_%s_%s", gvr.Group, gvr.Resource)

	group := gvr.Group
	if group == "" {
		group = "core"
	}

	if len(maxRelation) > maxLength {
		start := len(maxRelation) - maxLength
		if start > len(group) {
			return ""
		}
		return group[start:]
	}

	return group
}

// ResourceRelationName returns the sanitized group/resource part of a create,
// list, or watch relation. It reserves space for the longest prefix ("create_")
// and replaces dots with underscores so the result is a valid OpenFGA relation
// suffix. When the combined name exceeds OpenFGA's limit, it keeps a trailing
// slice plus a deterministic hash of the full group and resource so distinct
// API groups with the same long resource name do not collide.
func ResourceRelationName(gvr schema.GroupVersionResource) string {
	group := gvr.Group
	if group == "" {
		group = "core"
	}

	identifier := strings.ReplaceAll(fmt.Sprintf("%s_%s", group, gvr.Resource), ".", "_")
	available := MaxRelationNameLength - len("create_")
	if len(identifier) <= available {
		return identifier
	}

	sum := sha256.Sum256([]byte(group + "/" + gvr.Resource))
	suffix := hex.EncodeToString(sum[:])[:relationHashLength]
	prefixLen := available - len(suffix) - 1
	return fmt.Sprintf("%s_%s", identifier[len(identifier)-prefixLen:], suffix)
}
