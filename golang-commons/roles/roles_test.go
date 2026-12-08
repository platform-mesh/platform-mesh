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

package roles

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type role string

var all = []role{"controller", "initializer", "terminator"}

func TestFlag(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		want    []role
		wantErr string
	}{
		{name: "the default is every role", want: all},
		{name: "a subset keeps its order", args: []string{"--roles=controller,terminator,initializer"}, want: []role{"controller", "terminator", "initializer"}},
		{name: "one role", args: []string{"--roles", "terminator"}, want: []role{"terminator"}},
		{name: "repetitions are dropped", args: []string{"--roles=controller,controller"}, want: []role{"controller"}},
		{name: "a repeated flag adds", args: []string{"--roles=terminator", "--roles=controller"}, want: []role{"terminator", "controller"}},
		{name: "spaces are trimmed", args: []string{"--roles=controller, terminator"}, want: []role{"controller", "terminator"}},
		{name: "unknown role", args: []string{"--roles=controller,nope"}, wantErr: `unknown role "nope", the roles are controller,initializer,terminator`},
		{name: "empty", args: []string{"--roles="}, wantErr: "at least one role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flag := NewFlag(all...)
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			flag.AddFlag(fs)

			err := fs.Parse(tc.args)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, flag.Roles)
		})
	}
}

func TestFlagUsage(t *testing.T) {
	flag := NewFlag(all...)
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	flag.AddFlag(fs)

	assert.Equal(t, "controller,initializer,terminator", fs.Lookup("roles").DefValue)
	assert.Equal(t, all, flag.Roles)
}

func TestNewFlagCopiesKnown(t *testing.T) {
	known := []role{"controller", "terminator"}
	flag := NewFlag(known...)
	known[0] = "changed"
	require.NoError(t, flag.Set("controller"))
	assert.Equal(t, []role{"controller"}, flag.Roles)
}
