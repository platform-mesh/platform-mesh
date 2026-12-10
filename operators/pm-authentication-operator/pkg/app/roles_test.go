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

	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"

	"k8s.io/client-go/rest"
)

func TestEveryRoleRuns(t *testing.T) {
	for _, role := range AllRoles() {
		assert.NotNil(t, role.runFunc(), "role %s has no run function", role)
	}
}

func TestRunValidatesArguments(t *testing.T) {
	require.ErrorContains(t, Run(context.Background(), nil, nil, Deps{}), "kcp rest config must be set")
	require.ErrorContains(t, Run(context.Background(), &rest.Config{}, nil, Deps{}), "config must be set")
}

func TestRunValidatesRoles(t *testing.T) {
	log, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)
	cfg := config.NewConfig()
	run := func(roles ...Role) error {
		return Run(context.Background(), &rest.Config{}, &cfg, Deps{Log: log}, roles...)
	}
	require.ErrorContains(t, run(), "at least one role")
	require.ErrorContains(t, run(RoleController, "nope"), `unknown role "nope"`)
	require.ErrorContains(t, run(RoleTerminator, RoleTerminator), "set twice")
}
