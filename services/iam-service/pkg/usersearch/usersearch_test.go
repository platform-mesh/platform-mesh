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

package usersearch

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"go.platform-mesh.io/iam-service/pkg/graph"

	"k8s.io/utils/ptr"
)

func TestFilter(t *testing.T) {
	userRoles := []*graph.UserRoles{
		{User: &graph.User{UserID: "id-1", Email: "ada@example.com", FirstName: ptr.To("Ada"), LastName: ptr.To("Lovelace")}},
		{User: &graph.User{UserID: "id-2", Email: "alan@example.com", FirstName: ptr.To("Alan"), LastName: ptr.To("Turing")}},
		{User: &graph.User{UserID: "id-3", Email: "no_name@example.org"}},
		{User: nil},
	}
	all := []string{"ada@example.com", "alan@example.com", "no_name@example.org", ""}

	tests := map[string]struct {
		search string
		want   []string
	}{
		"empty search keeps everybody":      {search: "", want: all},
		"whitespace keeps everybody":        {search: " \t ", want: all},
		"first name":                        {search: "Alan", want: []string{"alan@example.com"}},
		"part of the last name, other case": {search: "LOVE", want: []string{"ada@example.com"}},
		"part of the email":                 {search: "example.com", want: []string{"ada@example.com", "alan@example.com"}},
		"user without names":                {search: "name@", want: []string{"no_name@example.org"}},
		"terms in different fields":         {search: "  turing  alan@ ", want: []string{"alan@example.com"}},
		"one term does not match":           {search: "ada turing", want: []string{}},
		"term does not span two fields":     {search: "adalovelace", want: []string{}},
		"underscore is a normal character":  {search: "a_a", want: []string{}},
		"the user id is not searched":       {search: "id-1", want: []string{}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			got := []string{}
			for _, ur := range Filter(userRoles, tt.search) {
				if ur.User == nil {
					got = append(got, "")
					continue
				}
				got = append(got, ur.User.Email)
			}

			assert.Equal(t, tt.want, got)
			assert.Len(t, userRoles, 4)
			assert.Equal(t, "Ada", *userRoles[0].User.FirstName)
		})
	}
}
