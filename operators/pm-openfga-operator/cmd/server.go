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
	"go.platform-mesh.io/golang-commons/sentry"
	"go.platform-mesh.io/pm-openfga-operator/pkg/app"

	ctrl "sigs.k8s.io/controller-runtime"

	_ "k8s.io/client-go/plugin/pkg/client/auth"
)

// roleNames is the value of --roles.
var roleNames = app.RoleNames(app.AllRoles())

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Run the pm-openfga-operator: all of its roles in one process, or the ones named by --roles",
	Long: `Run the pm-openfga-operator.

The operator is made of roles, each a manager of its own:

  controller       writes Stores, AuthorizationModels and account tuples to OpenFGA
  system           writes the bind tuples of APIExportPolicies to OpenFGA
  model-generator  generates AuthorizationModels from the APIBindings of an organization
  initializer      initializes organization and account workspaces
  terminator       cleans up after organization and account workspaces in deletion

By default all of them run in this process, on one kcp kubeconfig: its
credentials must reach the workspace of the APIExports (--kcp-workspace, or
the one the kubeconfig points at) and the workspace of the WorkspaceType
(--workspace-path). To run a role in a Deployment of its own, name it in
--roles there and leave it out everywhere else.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		roles, err := app.ParseRoles(roleNames)
		if err != nil {
			return fmt.Errorf("--roles: %w", err)
		}
		return runRoles(roles...)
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

	restCfg, err := getKubeconfigFromPath(operatorCfg.KCP.Kubeconfig)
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
		Log:          log,
		CommonConfig: defaultCfg,
	}, roles...); err != nil {
		log.Error().Err(err).Msg("problem running manager")
		return err
	}
	return nil
}
