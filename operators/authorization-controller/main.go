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
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/authorization-controller/pkg/app"

	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type options struct {
	kubeconfig          string
	readKubeconfig      string
	backendName         string
	backend             pmauthorization.Backend
	fgaAddr             string
	objectType          string
	healthAddr          string
	exportWorkspace     string
	endpointSlice       string
	importWorkspaces    []pmauthorization.LegacyWorkspace
	importWorkspaceFile string
}

func (o *options) addFlags(command *cobra.Command) {
	f := command.Flags()
	f.StringVar(&o.healthAddr, "health-probe-bind-address", ":8090", "health probe address")
	f.StringVar(&o.kubeconfig, "kcp-kubeconfig", "", "scoped kcp kubeconfig for role bindings and, in kube mode, APIExportPolicies")
	f.StringVar(&o.readKubeconfig, "kcp-read-kubeconfig", "", "scoped kcp kubeconfig with read-only content access to the core and providers APIExports")
	f.StringVar(&o.backendName, "authorization-backend", string(pmauthorization.BackendOpenFGA), "account authorization backend (openfga or kube)")
	f.StringVar(&o.exportWorkspace, "export-workspace", "root:platform-mesh-system", "workspace holding the APIExportEndpointSlices")
	f.StringVar(&o.endpointSlice, "api-export-endpoint-slice-name", "authorization.platform-mesh.io", "APIExportEndpointSlice claiming labelled RBAC")
	f.StringVar(&o.fgaAddr, "fga-target", "localhost:8081", "OpenFGA gRPC address, the server pm-openfga-operator manages")
	f.StringVar(&o.objectType, "fga-object-type", app.DefaultObjectType, "OpenFGA type of an account, as pm-openfga-operator's --fga-object-type")
	f.StringVar(&o.importWorkspaceFile, "import-legacy-workspace-file", "", "JSON inventory of account workspaces and stores for importing legacy role assignments")
}

func (o *options) validate() error {
	backend, err := pmauthorization.ParseBackend(o.backendName)
	if err != nil {
		return err
	}
	if o.importWorkspaceFile != "" {
		data, err := os.ReadFile(o.importWorkspaceFile)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &o.importWorkspaces); err != nil {
			return fmt.Errorf("decoding the legacy workspace inventory: %w", err)
		}
		if len(o.importWorkspaces) == 0 {
			return fmt.Errorf("legacy workspace inventory is empty")
		}
	}

	o.backend = backend
	if len(o.importWorkspaces) > 0 && backend != pmauthorization.BackendOpenFGA {
		return fmt.Errorf("legacy role assignments can only be imported from OpenFGA")
	}
	seen := make(map[string]bool, len(o.importWorkspaces))
	for _, workspace := range o.importWorkspaces {
		if workspace.Cluster == "" || strings.ContainsAny(workspace.Cluster, ":/") ||
			workspace.Origin == "" || workspace.Name == "" || workspace.StoreID == "" || seen[workspace.Cluster] {
			return fmt.Errorf("invalid legacy workspace inventory entry for %q", workspace.Cluster)
		}
		seen[workspace.Cluster] = true
	}
	if o.kubeconfig == "" {
		return fmt.Errorf("--kcp-kubeconfig is required")
	}
	if o.readKubeconfig == "" {
		return fmt.Errorf("--kcp-read-kubeconfig is required")
	}
	return nil
}

func main() {
	var opts options
	command := &cobra.Command{
		Use:          "authorization-controller",
		Short:        "Reconcile Platform Mesh account authorization",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(_ *cobra.Command, _ []string) error {
			if err := opts.validate(); err != nil {
				return err
			}
			ctrl.SetLogger(zap.New())
			cfg, err := clientcmd.BuildConfigFromFlags("", opts.kubeconfig)
			if err != nil {
				return err
			}
			readCfg, err := clientcmd.BuildConfigFromFlags("", opts.readKubeconfig)
			if err != nil {
				return err
			}
			return app.Run(ctrl.SetupSignalHandler(), cfg, readCfg, app.Config{
				Backend: opts.backend, ObjectType: opts.objectType, FGAAddress: opts.fgaAddr,
				HealthAddr: opts.healthAddr, ExportWorkspace: opts.exportWorkspace,
				EndpointSlice: opts.endpointSlice, ImportWorkspaces: opts.importWorkspaces,
			}, nil)
		},
	}
	opts.addFlags(command)
	cobra.CheckErr(command.Execute())
}
