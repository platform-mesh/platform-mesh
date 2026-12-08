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

// Package initcmd is the "init" command the Platform Mesh components share:
// a component installing its own objects into kcp (pmbootstrap.Init) and
// exiting. It runs as an init container of the component, with the
// kubeconfig the component then runs with.
package initcmd

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/spf13/cobra"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"

	"k8s.io/client-go/tools/clientcmd"
)

// New returns the "init" command of the component c. data, when not nil,
// returns what c's manifests are rendered with; it runs after the flags are
// parsed, so the caller can add flags of its own to the command and read
// them there.
func New(c pmbootstrap.Component, data func() (map[string]any, error)) *cobra.Command {
	var (
		kubeconfig string
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: fmt.Sprintf("install what %s owns in kcp, and exit", c.Name),
		Long: fmt.Sprintf(`Installs the objects %[1]s owns in its kcp workspace, %[2]s: its
APIExports with their schemas and endpoint slices, its bindings there and its
webhooks. It changes nothing else, and it is safe to run again.

It runs with the kubeconfig the component runs with: the one the
platform-mesh-operator hands it, admin of that workspace and of nothing else.`, c.Name, pmbootstrap.SystemWorkspace),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			rules := clientcmd.NewDefaultClientConfigLoadingRules()
			rules.ExplicitPath = kubeconfig
			cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
			if err != nil {
				return fmt.Errorf("loading the kcp kubeconfig: %w", err)
			}
			var values map[string]any
			if data != nil {
				if values, err = data(); err != nil {
					return err
				}
			}
			log := funcr.New(func(prefix, args string) { cmd.PrintErrln(prefix, args) }, funcr.Options{})
			if err := pmbootstrap.Init(ctx, cfg, c, pmbootstrap.InstallOptions{Data: values, Retry: timeout, Log: log}); err != nil {
				return err
			}
			cmd.Printf("Installed %s into %s\n", c.Name, pmbootstrap.SystemWorkspace)
			return nil
		},
	}
	cmd.Flags().StringVar(&kubeconfig, "init-kubeconfig", "", "kcp kubeconfig of the component (default: KUBECONFIG)")
	cmd.Flags().DurationVar(&timeout, "init-timeout", 10*time.Minute, "How long to keep trying: an API a manifest needs may not be served yet")
	return cmd
}
