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

	"github.com/spf13/cobra"

	"go.platform-mesh.io/marketplace/controller/app"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

const leaderElectionID = "marketplace-controller.platform-mesh.io"

var (
	controllerKubeconfig string
	leaderElect          bool
)

var controllerCmd = &cobra.Command{
	Use:   "controller",
	Short: "Write the RBAC the Policies ask for into the provider workspaces",
	RunE: func(*cobra.Command, []string) error {
		ctrl.SetLogger(klog.Background())
		cfg, err := clientcmd.BuildConfigFromFlags("", controllerKubeconfig)
		if err != nil {
			return fmt.Errorf("loading the kubeconfig: %w", err)
		}
		return runController(ctrl.SetupSignalHandler(), cfg)
	},
}

// runController blocks until ctx is done. cfg has to point at the workspace that holds the
// marketplace APIExportEndpointSlices.
func runController(ctx context.Context, cfg *rest.Config) error {
	// The lease lives in the runtime (pod) cluster.
	var leaderElectionConfig *rest.Config
	if leaderElect {
		var err error
		leaderElectionConfig, err = rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("loading the in-cluster config for leader election: %w", err)
		}
	}
	mgr, err := app.NewManager(cfg, manager.Options{
		LeaderElection:                leaderElect,
		LeaderElectionID:              leaderElectionID,
		LeaderElectionConfig:          leaderElectionConfig,
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		return err
	}

	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("running the manager: %w", err)
	}
	return nil
}
