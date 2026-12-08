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

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/platform-mesh/contrib/poc/authz/internal/kcpconfig"
	"go.platform-mesh.io/platform-mesh/contrib/poc/authz/internal/validation"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/clientcmd"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func main() {
	scheme := runtime.NewScheme()
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	var kubeconfig, casesPath, output, backend, revision, fixtureScript string
	command := &cobra.Command{Use: "authz-validate", SilenceUsage: true, Short: "Run headless API and access-review scenarios and write presentation evidence", RunE: func(cmd *cobra.Command, args []string) error {
		if _, err := pmauthorization.ParseBackend(backend); err != nil {
			return err
		}
		if revision == "" {
			return fmt.Errorf("--revision is required for reproducible evidence")
		}
		if kubeconfig == "" {
			return fmt.Errorf("--kcp-kubeconfig is required")
		}
		cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(casesPath)
		if err != nil {
			return err
		}
		cases, err := validation.ParseCases(data)
		if err != nil {
			return err
		}
		report := validation.ValidationReport{Profile: backend, Revision: revision, Started: time.Now().UTC(), IdentityMode: "ordinary impersonated API probes"}
		factory := func(workspace string) (ctrlruntimeclient.Client, error) {
			return ctrlruntimeclient.New(kcpconfig.ForWorkspace(cfg, workspace), ctrlruntimeclient.Options{Scheme: scheme})
		}
		report.Results, err = validation.ValidateCases(cmd.Context(), cfg, factory, cases, func(ctx context.Context, c validation.ValidationCase) error {
			if fixtureScript == "" {
				return fmt.Errorf("--fixture-script is required for %s", c.Before)
			}
			command := exec.CommandContext(ctx, "bash", fixtureScript, c.Before, c.Workspace, c.User, c.Role)
			command.Env = append(os.Environ(), "KUBECONFIG="+kubeconfig)
			command.Stdout, command.Stderr = cmd.OutOrStdout(), cmd.ErrOrStderr()
			return command.Run()
		})
		if err != nil {
			return err
		}
		if err := validation.WriteReport(output, report); err != nil {
			return err
		}
		failed := 0
		for _, r := range report.Results {
			if r.Classification == "defect" {
				failed++
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", r.ID, r.Reason)
			}
		}
		if failed > 0 {
			return fmt.Errorf("%d validation checks failed; see %s/results.md", failed, output)
		}
		return nil
	}}
	f := command.Flags()
	f.StringVar(&kubeconfig, "kcp-kubeconfig", "", "administrator kubeconfig")
	f.StringVar(&casesPath, "cases", "", "scenario JSON file")
	f.StringVar(&output, "output", "contrib/poc/authz/results/latest", "evidence directory")
	f.StringVar(&backend, "backend", "", "observed authorization backend (openfga or kube)")
	f.StringVar(&fixtureScript, "fixture-script", "", "script implementing the shipped fixture operations")
	f.StringVar(&revision, "revision", "", "source revision including dirty marker when applicable")
	cobra.CheckErr(command.Execute())
}
