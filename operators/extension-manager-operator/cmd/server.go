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
	"context"
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"go.platform-mesh.io/extension-manager-operator/pkg/app"
	"go.platform-mesh.io/extension-manager-operator/pkg/config"
	platformmeshcontext "go.platform-mesh.io/golang-commons/context"
	commonroles "go.platform-mesh.io/golang-commons/roles"
	"go.platform-mesh.io/golang-commons/traces"

	ctrl "sigs.k8s.io/controller-runtime"

	_ "k8s.io/client-go/plugin/pkg/client/auth"
)

// role is a part of the extension-manager-operator. A process runs any
// number of them: all of them by default, or a subset when the roles are
// spread over several Deployments.
type role string

const (
	// roleController reconciles ContentConfigurations.
	roleController role = "controller"
	// roleValidation serves the configuration validation endpoint.
	roleValidation role = "validation"
)

var allRoles = []role{roleController, roleValidation}

// roleNames is the value of --roles.
var roleNames = commonroles.Names(allRoles)

var serverCmd = &cobra.Command{
	Use:     "server",
	Aliases: []string{"operator"},
	Short:   "Run the extension-manager-operator: all of its roles in one process, or the ones named by --roles",
	Long: `Run the extension-manager-operator.

The operator is made of roles:

  controller  reconciles ContentConfigurations
  validation  serves the configuration validation endpoint

By default both run in this process. To run a role in a Deployment of its
own, name it in --roles there and leave it out everywhere else.`,
	RunE: func(_ *cobra.Command, _ []string) error { // coverage-ignore
		roles, err := commonroles.Parse(roleNames, allRoles)
		if err != nil {
			return fmt.Errorf("--%s: %w", commonroles.FlagName, err)
		}
		serverCfg.EntityTypeValidationEnabled = operatorCfg.EntityTypeValidationEnabled
		return runRoles(roles...)
	},
}

// runRoles runs roles in this process until one of them fails or the
// process is told to stop.
func runRoles(roles ...role) error { // coverage-ignore
	log.Info().Strs("roles", commonroles.Names(roles)).Msg("Starting server")

	logName := "srv"
	if slices.Contains(roles, roleController) {
		logName = "controller-runtime"
	}
	ctrl.SetLogger(log.ComponentLogger(logName).Logr())

	ctx, _, shutdown := platformmeshcontext.StartContext(log, operatorCfg, defaultCfg.ShutdownTimeout)
	defer shutdown()

	var err error
	var traceProviderShutdown func(ctx context.Context) error
	if defaultCfg.Tracing.Enabled {
		traceProviderShutdown, err = traces.InitProvider(ctx, defaultCfg.Tracing.Collector)
		if err != nil {
			return fmt.Errorf("starting gRPC-Sidecar TracerProvider: %w", err)
		}
	} else {
		traceProviderShutdown, err = traces.InitLocalProvider(ctx, defaultCfg.Tracing.Collector, false)
		if err != nil {
			return fmt.Errorf("starting local TracerProvider: %w", err)
		}
	}
	defer func() {
		if err := traceProviderShutdown(ctx); err != nil {
			log.Error().Err(err).Msg("failed to shutdown TracerProvider")
		}
	}()

	g, roleCtx := errgroup.WithContext(ctx)
	for _, r := range roles {
		run := runController
		if r == roleValidation {
			run = runValidation
		}
		g.Go(func() error {
			if err := run(roleCtx); err != nil {
				return fmt.Errorf("%s role: %w", r, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		log.Error().Err(err).Msg("operator failed")
		return err
	}
	return nil
}

func runController(ctx context.Context) error { // coverage-ignore
	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	return app.Run(ctx, restCfg, &config.Config{Common: defaultCfg, Operator: operatorCfg}, app.Deps{Log: log})
}
