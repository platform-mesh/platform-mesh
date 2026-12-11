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
	"errors"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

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
	RoleModelGenerator Role = "generator"
	// RoleInitializer is the initializer role, see RunInitializer.
	RoleInitializer Role = "initializer"
	// RoleTerminator is the terminator role, see RunTerminator.
	RoleTerminator Role = "terminator"
)

// AllRoles returns every role of the operator, in the order Run starts them.
func AllRoles() []Role {
	return []Role{RoleController, RoleSystem, RoleModelGenerator, RoleInitializer, RoleTerminator}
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
// kcpCfg is the kcp rest config of every role that has none of its own in
// deps.RoleKCPConfigs. cfg.KCP.Workspace names the workspace that holds the
// APIExportEndpointSlices (empty: the one the rest config points at); the
// initializer and the terminator run against cfg.WorkspacePath instead, the
// workspace of their WorkspaceType. So the credentials of a rest config that
// several roles share must reach the workspaces of all of them.
//
// The first role serves the metrics and the health probes of the process:
// the metrics registry is shared, and a second manager cannot bind the same
// addresses.
func Run(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps, roles ...Role) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	if len(roles) == 0 {
		return errors.New("at least one role must be set")
	}
	for i, role := range roles {
		if role.runFunc() == nil {
			return fmt.Errorf("unknown role %q, the roles are %q", role, AllRoles())
		}
		if slices.Contains(roles[:i], role) {
			return fmt.Errorf("role %q is set twice", role)
		}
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
		roleKCPCfg := kcpCfg
		if own := deps.RoleKCPConfigs[role]; own != nil {
			roleKCPCfg = own
		}
		run := role.runFunc()
		g.Go(func() error {
			deps.Log.Info().Str("role", string(role)).Msg("starting role")
			if err := run(ctx, roleKCPCfg, &roleCfg, roleDeps); err != nil {
				return fmt.Errorf("%s role: %w", role, err)
			}
			return nil
		})
	}
	return g.Wait()
}
