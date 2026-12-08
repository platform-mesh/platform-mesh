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
	"os"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"go.platform-mesh.io/extension-manager-operator/pkg/app"
	"go.platform-mesh.io/extension-manager-operator/pkg/config"
	platformmeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/logger"

	ctrl "sigs.k8s.io/controller-runtime"
)

var (
	scheme   = app.NewScheme()
	setupLog = ctrl.Log.WithName("setup")

	operatorCfg *config.OperatorConfig
	serverCfg   *config.ServerConfig
	defaultCfg  *platformmeshconfig.CommonServiceConfig
	log         *logger.Logger
)

var rootCmd = &cobra.Command{
	Use:   "extension-manager-operator",
	Short: "operator to reconcile ContentConfiguration",
}

func init() { // coverage-ignore
	defaultCfg = platformmeshconfig.NewDefaultConfig()
	operatorCfg = config.NewOperatorConfig()
	serverCfg = config.NewServerConfig()

	rootCmd.AddCommand(serverCmd)

	defaultCfg.AddFlags(rootCmd.PersistentFlags())
	// The server command runs both roles. --entity-type-validation-enabled
	// is a flag of both of them: it is the controller's here, and the command
	// copies its value to the validation role.
	operatorCfg.AddFlags(serverCmd.Flags())
	validationFlags := pflag.NewFlagSet("validation", pflag.ContinueOnError)
	serverCfg.AddFlags(validationFlags)
	serverCmd.Flags().AddFlagSet(validationFlags) // leaves out the flags that are there already
	rolesFlag.AddFlag(serverCmd.Flags())

	cobra.OnInitialize(initLog)
}

func initLog() { // coverage-ignore
	logcfg := logger.DefaultConfig()
	logcfg.Level = defaultCfg.Log.Level
	logcfg.NoJSON = defaultCfg.Log.NoJson

	var err error
	log, err = logger.New(logcfg)
	if err != nil {
		setupLog.Error(err, "unable to create logger")
		os.Exit(1)
	}
}

func Execute() { // coverage-ignore
	cobra.CheckErr(rootCmd.Execute())
}
