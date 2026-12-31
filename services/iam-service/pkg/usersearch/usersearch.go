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

// Package usersearch filters users by a search text.
package usersearch

import (
	"slices"
	"strings"

	"go.platform-mesh.io/iam-service/pkg/graph"

	"k8s.io/utils/ptr"
)

// Filter returns the entries whose user matches search. Every whitespace separated term has to be part of
// the email, first or last name, ignoring case. An empty search matches everybody.
func Filter(userRoles []*graph.UserRoles, search string) []*graph.UserRoles {
	terms := strings.Fields(strings.ToLower(search))
	if len(terms) == 0 {
		return userRoles
	}

	matching := make([]*graph.UserRoles, 0, len(userRoles))
	for _, ur := range userRoles {
		if matches(ur.User, terms) {
			matching = append(matching, ur)
		}
	}

	return matching
}

func matches(user *graph.User, terms []string) bool {
	if user == nil {
		return false
	}

	// A term has no whitespace, so it can't match across two fields.
	fields := strings.ToLower(user.Email + " " + ptr.Deref(user.FirstName, "") + " " + ptr.Deref(user.LastName, ""))

	return !slices.ContainsFunc(terms, func(term string) bool {
		return !strings.Contains(fields, term)
	})
}
