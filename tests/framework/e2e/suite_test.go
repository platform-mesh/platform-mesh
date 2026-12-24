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

package e2e

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSelected(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		suites string
		suite  string
		want   bool
	}{
		"default selects parallel":        {suites: "", suite: Parallel, want: true},
		"default leaves out serial":       {suites: "", suite: Serial, want: false},
		"only serial":                     {suites: "serial", suite: Serial, want: true},
		"only serial leaves out parallel": {suites: "serial", suite: Parallel, want: false},
		"both":                            {suites: "parallel,serial", suite: Serial, want: true},
		"spaces around names":             {suites: " parallel , serial ", suite: Serial, want: true},
		"unknown suite":                   {suites: "parallel", suite: "other", want: false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, c.want, selected(c.suites, c.suite))
		})
	}
}
