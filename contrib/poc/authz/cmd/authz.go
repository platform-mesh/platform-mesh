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
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/platform-mesh/contrib/poc/authz/internal/authz"

	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	multi "sigs.k8s.io/multicluster-runtime/providers/multi"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
)

// exportSource names an APIExport provider, its endpoint slice and the identity
// it is reached with.
type exportSource struct {
	name, slice string
	cfg         *rest.Config
}

// exportClients returns per-workspace clients through an APIExport provider.
// Clients are uncached, so CreateOrUpdate never acts on a stale read, and
// built once per workspace.
func exportClients(ctx context.Context, provider *pathaware.Provider) authz.ClientFor {
	type workspaceClient struct {
		cluster cluster.Cluster
		client  ctrlruntimeclient.Client
	}
	var lock sync.Mutex
	clients := map[string]workspaceClient{}
	return func(workspace string) (ctrlruntimeclient.Client, error) {
		lock.Lock()
		defer lock.Unlock()
		current, err := provider.Get(ctx, multicluster.ClusterName(workspace))
		if err != nil {
			delete(clients, workspace)
			return nil, err
		}
		if cached := clients[workspace]; cached.cluster == current {
			return cached.client, nil
		}
		c, err := ctrlruntimeclient.New(current.GetConfig(), ctrlruntimeclient.Options{Scheme: scheme})
		if err != nil {
			return nil, err
		}
		clients[workspace] = workspaceClient{cluster: current, client: c}
		return c, nil
	}
}

func unavailable(export string) authz.ClientFor {
	return func(string) (ctrlruntimeclient.Client, error) {
		return nil, fmt.Errorf("%s is not served with this backend", export)
	}
}

func init() {
	var kubeconfig, readKubeconfig, backendName, fgaAddr, objectType, healthAddr, exportWorkspace, endpointSlice string
	var interval time.Duration
	command := &cobra.Command{Use: "authz", Short: "Experimental account authorization controller", RunE: func(cmd *cobra.Command, args []string) error {
		backend, err := pmauthorization.ParseBackend(backendName)
		if err != nil {
			return err
		}
		if interval <= 0 {
			return fmt.Errorf("poll interval must be positive")
		}
		ctrl.SetLogger(zap.New())
		ctx := ctrl.SetupSignalHandler()
		reconciler := &authz.Reconciler{Backend: backend}
		serverErrors := make(chan error, 2)
		if backend == pmauthorization.BackendOpenFGA {
			// Role assignments are written into the stores pm-openfga-operator manages;
			// pm-openfga-authz-webhook decides on them.
			conn, err := grpc.NewClient(fgaAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			reconciler.FGA = &authz.FGA{Client: fga.NewOpenFGAServiceClient(conn), ObjectType: objectType}
		}
		health := &authz.Health{}
		healthServer := &http.Server{Addr: healthAddr, Handler: health.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go func() { serverErrors <- healthServer.ListenAndServe() }()
		defer func() {
			health.SetReady(false)
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = healthServer.Shutdown(shutdown)
		}()
		// Two scoped identities, no kcp admin: each reaches workspaces only
		// through the virtual workspaces of the APIExports it was granted.
		cfg, err := getKubeconfigFromPath(kubeconfig)
		if err != nil {
			return err
		}
		if readKubeconfig == "" {
			return fmt.Errorf("--kcp-read-kubeconfig is required")
		}
		readCfg, err := getKubeconfigFromPath(readKubeconfig)
		if err != nil {
			return err
		}
		exportCfg := authz.WorkspaceConfig(cfg, exportWorkspace)
		readExportCfg := authz.WorkspaceConfig(readCfg, exportWorkspace)
		exports := []exportSource{
			// The authorization export claims labelled account RBAC.
			{"assignments", endpointSlice, exportCfg},
			{"core", "core.platform-mesh.io", readExportCfg},
		}
		if backend == pmauthorization.BackendKube {
			exports = append(exports,
				exportSource{"providers", "providers.platform-mesh.io", readExportCfg},
				exportSource{"system", "system.platform-mesh.io", exportCfg})
		}
		providers := multi.New(multi.Options{Separator: "/"})
		byName := map[string]*pathaware.Provider{}
		for _, export := range exports {
			provider, err := pathaware.New(export.cfg, export.slice, apiexport.Options{Scheme: scheme})
			if err != nil {
				return fmt.Errorf("creating %s APIExport provider: %w", export.name, err)
			}
			if err := providers.AddProvider(export.name, provider); err != nil {
				return err
			}
			byName[export.name] = provider
		}
		reconciler.Workspaces = authz.Workspaces{
			Authorization: exportClients(ctx, byName["assignments"]),
			Core:          exportClients(ctx, byName["core"]),
			Providers:     unavailable("providers.platform-mesh.io"),
			System:        unavailable("system.platform-mesh.io"),
		}
		// AccountInfos expand wildcard APIExportPolicy expressions and find
		// an account's children.
		reconciler.Accounts = byName["core"].Lister()
		controller := &authz.Controller{Reconciler: reconciler, Accounts: reconciler.Accounts}
		if backend == pmauthorization.BackendKube {
			reconciler.Workspaces.Providers = exportClients(ctx, byName["providers"])
			reconciler.Workspaces.System = exportClients(ctx, byName["system"])
			reconciler.Policies = byName["system"].Lister()
			controller.Bindings = byName["core"].Lister()
		}
		mgr, err := mcmanager.New(exportCfg, providers, mcmanager.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
		if err != nil {
			return fmt.Errorf("creating manager: %w", err)
		}
		if err := controller.SetupWithManager(mgr); err != nil {
			return err
		}
		go func() {
			if err := mgr.Start(ctx); err != nil {
				serverErrors <- err
			}
		}()
		health.SetReady(true)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			// With OpenFGA, pm-openfga-operator projects APIExportPolicies.
			if backend == pmauthorization.BackendKube {
				attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := reconciler.ReconcilePolicies(attempt)
				cancel()
				if err != nil {
					slog.Error("APIExportPolicy reconciliation pending", "error", err)
				}
			}
			select {
			case <-ctx.Done():
				return nil
			case err := <-serverErrors:
				if !errors.Is(err, http.ErrServerClosed) {
					return err
				}
				return nil
			case <-ticker.C:
			}
		}
	}}
	f := command.Flags()
	f.StringVar(&healthAddr, "health-probe-bind-address", ":8090", "health probe address")
	f.StringVar(&kubeconfig, "kcp-kubeconfig", "", "scoped kcp kubeconfig with content access to the authorization and system APIExports")
	f.StringVar(&readKubeconfig, "kcp-read-kubeconfig", "", "scoped kcp kubeconfig with read-only content access to the core and providers APIExports")
	f.StringVar(&backendName, "authorization-backend", string(pmauthorization.BackendOpenFGA), "account authorization backend (openfga or kube)")
	f.StringVar(&exportWorkspace, "export-workspace", "root:platform-mesh-system", "workspace holding the APIExportEndpointSlices")
	f.StringVar(&endpointSlice, "api-export-endpoint-slice-name", "authorization.platform-mesh.io", "APIExportEndpointSlice claiming labelled RBAC")
	f.DurationVar(&interval, "poll-interval", time.Second, "APIExportPolicy reconciliation interval")
	f.StringVar(&fgaAddr, "fga-target", "localhost:8081", "OpenFGA gRPC address, the server pm-openfga-operator manages")
	f.StringVar(&objectType, "fga-object-type", authz.DefaultObjectType, "OpenFGA type of an account, as pm-openfga-operator's --fga-object-type")
	rootCmd.AddCommand(command)
}
