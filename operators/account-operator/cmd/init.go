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
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	pmbootstrap "go.platform-mesh.io/apis/bootstrap"
	accountoperator "go.platform-mesh.io/apis/static-assets/components/account-operator"

	ctrl "sigs.k8s.io/controller-runtime"
)

var initOpts struct {
	webhookURL    string
	webhookCAFile string
	timeout       time.Duration
}

// initCmd installs what the account-operator needs inside kcp: the same
// manifests the platform-mesh-operator applies for it in a cluster.
var initCmd = &cobra.Command{
	Use:   "init",
	Short: "install what the account-operator needs into kcp",
	Long: `Installs the core.platform-mesh.io APIExport with its schemas, its bindings and
the admission webhooks of Accounts into kcp, and exits.

It needs a kubeconfig of a kcp admin (KUBECONFIG or --kubeconfig) and the
workspaces of the platform (root:platform-mesh-system, root:orgs) to exist.
In a cluster the platform-mesh-operator installs the same manifests.`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runInit(ctx)
	},
}

// addInitCommand registers initCmd; it runs after operatorCfg has its
// defaults.
func addInitCommand() {
	rootCmd.AddCommand(initCmd)
	fs := initCmd.Flags()
	fs.StringVar(&initOpts.webhookURL, "webhooks-url", "", "Base URL at which kcp reaches the admission webhooks; empty is the account-operator Service of a cluster")
	fs.StringVar(&initOpts.webhookCAFile, "webhooks-ca-file", "", "PEM file with the CA of the webhook serving certificate (default: ca.crt in --webhooks-cert-dir)")
	fs.StringVar(&operatorCfg.Webhooks.CertDir, "webhooks-cert-dir", operatorCfg.Webhooks.CertDir, "Webhook certificate directory, as given to the operator")
	fs.DurationVar(&initOpts.timeout, "timeout", 2*time.Minute, "How long to keep trying")
}

func runInit(ctx context.Context) error {
	caFile := initOpts.webhookCAFile
	if caFile == "" {
		caFile = filepath.Join(operatorCfg.Webhooks.CertDir, "ca.crt")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		return fmt.Errorf("reading the CA of the webhooks: %w", err)
	}
	kcpCfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("getting rest config: %w", err)
	}
	opts := accountoperator.Options{WebhookURL: initOpts.webhookURL, WebhookCA: ca}
	err = pmbootstrap.InstallComponent(ctx, kcpCfg, accountoperator.Component, pmbootstrap.InstallOptions{
		Data:  opts.Data(),
		Retry: initOpts.timeout,
		Log:   log.Logr(),
	})
	if err != nil {
		return err
	}
	log.Info().Msg("Installed the account-operator into kcp")
	return nil
}
