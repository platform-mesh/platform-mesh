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
	"os"
	"path/filepath"

	accountoperator "go.platform-mesh.io/apis/static-assets/components/account-operator"
	"go.platform-mesh.io/golang-commons/bootstrap/initcmd"
)

func init() {
	var (
		certDir string
		url     string
		enabled bool
	)
	initCmd := initcmd.New(accountoperator.Component, func() (map[string]any, error) {
		if !enabled {
			return accountoperator.Options{WebhooksDisabled: true}.Data(), nil
		}
		ca, err := os.ReadFile(filepath.Join(certDir, "ca.crt"))
		if err != nil {
			return nil, fmt.Errorf("reading the CA of the webhooks: %w", err)
		}
		return accountoperator.Options{WebhookURL: url, WebhookCA: ca}.Data(), nil
	})
	initCmd.Flags().StringVar(&certDir, "webhooks-cert-dir", "/certs", "Webhook certificate directory, as given to the operator; its ca.crt is what kcp verifies the webhooks with")
	initCmd.Flags().StringVar(&url, "webhooks-url", "", "Base URL at which kcp reaches the admission webhooks; empty is the account-operator Service of a cluster")
	initCmd.Flags().BoolVar(&enabled, "webhooks-enabled", true, "Register the admission webhooks; false for an account-operator that runs without them")
	rootCmd.AddCommand(initCmd)
}
