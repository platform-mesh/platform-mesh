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
	"errors"

	"github.com/spf13/cobra"

	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/logger"
	commonroles "go.platform-mesh.io/golang-commons/roles"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/app"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
)

var (
	defaultCfg *platformeshconfig.CommonServiceConfig
	// operatorCfg is the config of whichever role command runs: each of them
	// binds its flags to it.
	operatorCfg config.Config
	log         *logger.Logger
)

var rootCmd = &cobra.Command{
	Use: "pm-keycloak-operator",
}

func init() {
	defaultCfg = platformeshconfig.NewDefaultConfig()
	operatorCfg = config.NewConfig()
	initContainerCfg = config.NewInitContainerConfig()

	defaultCfg.AddFlags(rootCmd.PersistentFlags())

	rootCmd.AddCommand(serverCmd)
	operatorCfg.AddFlags(serverCmd.Flags())
	commonroles.AddFlag(serverCmd.Flags(), &roleNames)

	for _, role := range deprecatedRoleCommands {
		roleCmd := newDeprecatedRoleCommand(role.use, role.role)
		operatorCfg.AddFlags(roleCmd.Flags())
		rootCmd.AddCommand(roleCmd)
	}

	rootCmd.AddCommand(initContainerCmd)
	initContainerCfg.AddFlags(initContainerCmd.Flags())

	cobra.OnInitialize(initLog)
}

// deprecatedRoleCommands are the commands that ran a single role each before
// "server --roles" replaced them.
var deprecatedRoleCommands = []struct {
	use  string
	role app.Role
}{
	{"initializer", app.RoleInitializer},
	{"terminator", app.RoleTerminator},
}

func getKubeconfigFromPath(kubeconfigPath string) (*rest.Config, error) {
	if kubeconfigPath == "" {
		return nil, errors.New("missing value for required flag --kcp-kubeconfig")
	}
	cfg, err := clientcmd.LoadFromFile(kubeconfigPath)
	if err != nil {
		return nil, err
	}
	restCfg, err := clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return restCfg, err
	}
	return restCfg, nil
}

func initLog() { // coverage-ignore
	logcfg := logger.DefaultConfig()
	logcfg.Level = defaultCfg.Log.Level
	logcfg.NoJSON = defaultCfg.Log.NoJson

	var err error
	log, err = logger.New(logcfg)
	if err != nil {
		panic(err)
	}

	ctrl.SetLogger(log.Logr())
}

func Execute() {
	cobra.CheckErr(rootCmd.Execute())
}
