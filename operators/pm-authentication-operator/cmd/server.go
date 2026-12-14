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
	"github.com/spf13/cobra"

	platformeshcontext "go.platform-mesh.io/golang-commons/context"
	commonroles "go.platform-mesh.io/golang-commons/roles"
	"go.platform-mesh.io/golang-commons/sentry"
	"go.platform-mesh.io/pm-authentication-operator/pkg/app"

	ctrl "sigs.k8s.io/controller-runtime"

	_ "k8s.io/client-go/plugin/pkg/client/auth"
)

// rolesFlag is the value of --roles.
var rolesFlag = commonroles.NewFlag(app.AllRoles()...)

var serverCmd = &cobra.Command{
	Use:   "server",
	Short: "Run the pm-authentication-operator: all of its roles in one process, or the ones named by --roles",
	Long: `Run the pm-authentication-operator.

The operator is made of roles, each a manager of its own:

  controller   keeps the kcp authentication configuration of every
               organization in step with the OIDC information in the
               organization's AccountInfo
  initializer  creates the authentication configuration of new organization
               workspaces
  terminator   removes it for organization workspaces in deletion

By default all of them run in this process, on one kcp kubeconfig: it points
at the workspace of the core APIExport, and its credentials must also reach
root:orgs and the workspace of the WorkspaceType (--workspace-path). To run a
role in a Deployment of its own, name it in --roles there and leave it out
everywhere else.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runRoles(rolesFlag.Roles...)
	},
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
