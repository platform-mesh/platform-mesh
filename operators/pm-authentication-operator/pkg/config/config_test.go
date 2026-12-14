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

package config

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigDefaults(t *testing.T) {
	cfg := NewConfig()

	assert.Equal(t, "root:authentication", cfg.InitializerName())
	assert.Equal(t, "root:authentication", cfg.TerminatorName())
	assert.Equal(t, "groups", cfg.GroupClaim)
	assert.Equal(t, "email", cfg.UserClaim)
}

func TestConfigFlags(t *testing.T) {
	cfg := NewConfig()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	require.NoError(t, fs.Parse([]string{
		"--workspace-type-name=auth",
		"--group-claim=roles",
		"--user-claim=sub",
		"--additional-audiences=a,b",
		"--development-allow-unverified-emails",
	}))

	assert.Equal(t, "root:auth", cfg.InitializerName())
	assert.Equal(t, "roles", cfg.GroupClaim)
	assert.Equal(t, "sub", cfg.UserClaim)
	assert.Equal(t, []string{"a", "b"}, cfg.AdditionalAudiences)
	assert.True(t, cfg.DevelopmentAllowUnverifiedEmails)
}
