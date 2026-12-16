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

package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	platformeshcontext "go.platform-mesh.io/golang-commons/context"
	commonroles "go.platform-mesh.io/golang-commons/roles"
	"go.platform-mesh.io/golang-commons/sentry"
	"go.platform-mesh.io/pm-openfga-operator/pkg/app"

	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"

	_ "k8s.io/client-go/plugin/pkg/client/auth"
)

// rolesFlag is the value of --roles.
var rolesFlag = commonroles.NewFlag(app.AllRoles()...)

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Run the pm-openfga-operator: all of its roles in one process, or the ones named by --roles",
	Long: `Run the pm-openfga-operator.

The operator is made of roles, each a manager of its own:

  controller       writes Stores, AuthorizationModels and account tuples to OpenFGA
  system           writes the bind tuples of APIExportPolicies to OpenFGA
  generator        generates AuthorizationModels from the APIBindings of an organization
  initializer      initializes organization and account workspaces
  terminator       cleans up after organization and account workspaces in deletion

By default all of them run in this process, on one kcp kubeconfig: its
credentials must reach the workspace of the APIExports (--kcp-workspace, or
the one the kubeconfig points at) and the workspace of the WorkspaceType
(--workspace-path). When they do not, give the initializer and the terminator
kubeconfigs of their own with --initializer-kcp-kubeconfig and
--terminator-kcp-kubeconfig (and the system role with --system-kcp-kubeconfig). To run a role in a Deployment of its own, name it in
--roles there and leave it out everywhere else.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runRoles(rolesFlag.Roles...)
	},
}

// newDeprecatedRoleCommand returns the command that ran role alone before
// "server --roles" did.
func newDeprecatedRoleCommand(use string, role app.Role) *cobra.Command {
	return &cobra.Command{
		Use:        use,
		Short:      fmt.Sprintf("Run the %s role alone", role),
		Deprecated: fmt.Sprintf("use \"server --roles=%s\"", role),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRoles(role)
		},
	}
}

func runRoles(roles ...app.Role) error {
	ctrl.SetLogger(log.ComponentLogger("controller-runtime").Logr())

	ctx, _, shutdown := platformeshcontext.StartContext(log, defaultCfg, defaultCfg.ShutdownTimeout)
	defer shutdown()

	restCfg, roleKCPConfigs, err := kcpConfigs(roles)
	if err != nil {
		log.Error().Err(err).Msg("unable to get kcp kubeconfig")
		return err
	}

	if defaultCfg.Sentry.Dsn != "" {
		err := sentry.Start(ctx,
			defaultCfg.Sentry.Dsn, defaultCfg.Environment, defaultCfg.Region,
			defaultCfg.Image.Name, defaultCfg.Image.Tag,
		)
		if err != nil {
			log.Fatal().Err(err).Msg("Sentry init failed")
		}

		defer platformeshcontext.Recover(log)
	}

	if err := app.Run(ctx, restCfg, &operatorCfg, app.Deps{
		Log:            log,
		CommonConfig:   defaultCfg,
		RoleKCPConfigs: roleKCPConfigs,
	}, roles...); err != nil {
		log.Error().Err(err).Msg("problem running manager")
		return err
	}
	return nil
}

// kcpConfigs returns the kcp rest configs of roles: the one of
// --kcp-kubeconfig, and the ones of the roles that have a kubeconfig of their
// own. --kcp-kubeconfig is only read when a role needs it, so a process that
// runs none of them does not have to mount it.
func kcpConfigs(roles []app.Role) (*rest.Config, map[app.Role]*rest.Config, error) {
	paths := map[app.Role]string{
		app.RoleInitializer: operatorCfg.KCP.InitializerKubeconfig,
		app.RoleTerminator:  operatorCfg.KCP.TerminatorKubeconfig,
		app.RoleSystem:      operatorCfg.KCP.SystemKubeconfig,
	}
	own := map[app.Role]*rest.Config{}
	var shared, last *rest.Config
	for _, role := range roles {
		path := paths[role]
		if path == "" {
			if shared == nil {
				cfg, err := getKubeconfigFromPath(operatorCfg.KCP.Kubeconfig)
				if err != nil {
					return nil, nil, err
				}
				shared = cfg
			}
			continue
		}
		cfg, err := getKubeconfigFromPath(path)
		if err != nil {
			return nil, nil, fmt.Errorf("kcp kubeconfig of the %s role: %w", role, err)
		}
		own[role] = cfg
		last = cfg
	}
	if shared == nil {
		// No role reads it: every role has its own.
		shared = last
	}
	return shared, own, nil
}
