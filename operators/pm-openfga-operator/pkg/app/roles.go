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
	"fmt"

	"golang.org/x/sync/errgroup"

	commonroles "go.platform-mesh.io/golang-commons/roles"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"

	"k8s.io/client-go/rest"
)

// Role is a part of the operator that runs on a manager of its own. A
// process runs any number of them: all of them by default, or a subset when
// the roles are spread over several Deployments.
type Role string

const (
	// RoleController is the fga role, see RunOperator.
	RoleController Role = "controller"
	// RoleSystem is the system role, see RunSystem.
	RoleSystem Role = "system"
	// RoleModelGenerator is the model-generator role, see RunModelGenerator.
	RoleModelGenerator Role = "model-generator"
	// RoleInitializer is the initializer role, see RunInitializer.
	RoleInitializer Role = "initializer"
	// RoleTerminator is the terminator role, see RunTerminator.
	RoleTerminator Role = "terminator"
)

// AllRoles returns every role of the operator, in the order Run starts them.
func AllRoles() []Role {
	return []Role{RoleController, RoleSystem, RoleModelGenerator, RoleInitializer, RoleTerminator}
}

// RoleNames returns the names of roles.
func RoleNames(roles []Role) []string {
	return commonroles.Names(roles)
}

// ParseRoles turns role names into roles, dropping repetitions. It fails on
// a name that is not a role and on an empty list.
func ParseRoles(names []string) ([]Role, error) {
	return commonroles.Parse(names, AllRoles())
}

type runFunc func(context.Context, *rest.Config, *config.Config, Deps) error

func (r Role) runFunc() runFunc {
	switch r {
	case RoleController:
		return RunOperator
	case RoleSystem:
		return RunSystem
	case RoleModelGenerator:
		return RunModelGenerator
	case RoleInitializer:
		return RunInitializer
	case RoleTerminator:
		return RunTerminator
	}
	return nil
}

// Run runs roles in this process until ctx is done or one of them fails,
// each on a manager and a leader election lease of its own.
//
// kcpCfg is one kcp rest config for all of them. cfg.KCP.Workspace names the
// workspace in it that holds the APIExportEndpointSlices (empty: the one
// kcpCfg points at); the initializer and the terminator run against
// cfg.WorkspacePath instead, the workspace of their WorkspaceType. So the
// credentials of kcpCfg must reach both.
//
// The first role serves the metrics and the health probes of the process:
// the metrics registry is shared, and a second manager cannot bind the same
// addresses.
func Run(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps, roles ...Role) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	roles, err := ParseRoles(RoleNames(roles))
	if err != nil {
		return err
	}

	g, ctx := errgroup.WithContext(ctx)
	for i, role := range roles {
		roleCfg := *cfg
		if role == RoleInitializer || role == RoleTerminator {
			roleCfg.KCP.Workspace = cfg.WorkspacePath
		}
		roleDeps := deps
		if i > 0 {
			commonCfg := *deps.CommonConfig
			commonCfg.Metrics.BindAddress = "0"
			commonCfg.HealthProbeBindAddress = "0"
			roleDeps.CommonConfig = &commonCfg
		}
		run := role.runFunc()
		g.Go(func() error {
			deps.Log.Info().Str("role", string(role)).Msg("starting role")
			if err := run(ctx, kcpCfg, &roleCfg, roleDeps); err != nil {
				return fmt.Errorf("%s role: %w", role, err)
			}
			return nil
		})
	}
	return g.Wait()
}
