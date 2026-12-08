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

package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"k8s.io/client-go/rest"
)

func TestParseRoles(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      []string
		want    []Role
		wantErr string
	}{
		{name: "all roles", in: RoleNames(AllRoles()), want: AllRoles()},
		{name: "a subset keeps its order", in: []string{"terminator", "initializer"}, want: []Role{RoleTerminator, RoleInitializer}},
		{name: "repetitions are dropped", in: []string{"controller", "controller"}, want: []Role{RoleController}},
		{name: "unknown role", in: []string{"controller", "nope"}, wantErr: `unknown role "nope"`},
		{name: "no roles", wantErr: "at least one role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseRoles(tc.in)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestEveryRoleRuns(t *testing.T) {
	for _, role := range AllRoles() {
		assert.NotNil(t, role.runFunc(), "role %s has no run function", role)
	}
}

func TestRunValidatesArguments(t *testing.T) {
	require.ErrorContains(t, Run(context.Background(), nil, nil, Deps{}), "kcp rest config must be set")
	require.ErrorContains(t, Run(context.Background(), &rest.Config{}, nil, Deps{}), "config must be set")
}
