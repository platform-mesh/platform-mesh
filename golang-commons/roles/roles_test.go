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

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      []string
		want    []role
		wantErr string
	}{
		{name: "all roles", in: Names(all), want: all},
		{name: "a subset keeps its order", in: []string{"terminator", "initializer"}, want: []role{"terminator", "initializer"}},
		{name: "repetitions are dropped", in: []string{"controller", "controller"}, want: []role{"controller"}},
		{name: "unknown role", in: []string{"controller", "nope"}, wantErr: `unknown role "nope"`},
		{name: "no roles", wantErr: "at least one role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.in, all)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestAddFlag(t *testing.T) {
	names := Names(all)
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	AddFlag(fs, &names)

	require.NoError(t, fs.Parse(nil))
	assert.Equal(t, Names(all), names, "the default is every role")

	require.NoError(t, fs.Parse([]string{"--roles=controller,terminator,initializer"}))
	assert.Equal(t, []string{"controller", "terminator", "initializer"}, names)
}

func TestAddMissingFlags(t *testing.T) {
	var first, second, port string
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	fs.StringVar(&first, "shared", "", "")
	AddMissingFlags(fs, func(fs *pflag.FlagSet) {
		fs.StringVar(&second, "shared", "", "")
		fs.StringVar(&port, "port", "", "")
	})

	require.NoError(t, fs.Parse([]string{"--shared=a", "--port=b"}))
	assert.Equal(t, "a", first)
	assert.Empty(t, second, "the overlapping flag was added twice")
	assert.Equal(t, "b", port)
}
