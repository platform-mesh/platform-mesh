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
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"go.platform-mesh.io/platform-mesh/contrib/poc/authz/internal/authz"

	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
)

func init() {
	var kubeconfig, backend, fgaAddr, storeName, cert, key, listen, healthAddr, exportWorkspace, endpointSlice string
	var policyWorkspaces []string
	var interval time.Duration
	var checksOnly, projectionOnly bool
	command := &cobra.Command{Use: "authz", Short: "Experimental authorization intent reconciler", RunE: func(cmd *cobra.Command, args []string) error {
		if backend != "rbac" && backend != "openfga" {
			return fmt.Errorf("backend must be rbac or openfga")
		}
		if checksOnly && projectionOnly {
			return fmt.Errorf("checks-only and projection-only are mutually exclusive")
		}
		if checksOnly && backend != "openfga" {
			return fmt.Errorf("checks-only requires OpenFGA")
		}
		if interval <= 0 {
			return fmt.Errorf("poll interval must be positive")
		}
		ctx := ctrl.SetupSignalHandler()
		reconciler := &authz.Reconciler{Backend: backend}
		serverErrors := make(chan error, 3)
		if backend == "openfga" {
			if !projectionOnly && (cert == "" || key == "") {
				return fmt.Errorf("OpenFGA mode requires --tls-cert and --tls-key")
			}
			conn, err := grpc.NewClient(fgaAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			if checksOnly {
				reconciler.FGA, err = authz.LoadFGA(ctx, fga.NewOpenFGAServiceClient(conn), storeName)
			} else {
				reconciler.FGA, err = authz.NewFGA(ctx, fga.NewOpenFGAServiceClient(conn), storeName)
			}
			if err != nil {
				return err
			}
			if !projectionOnly {
				server := &http.Server{Addr: listen, Handler: reconciler.FGA.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second}
				go func() { serverErrors <- server.ListenAndServeTLS(cert, key) }()
				defer func() {
					shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_ = server.Shutdown(shutdown)
				}()
			}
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
		if !checksOnly {
			cfg, err := getKubeconfigFromPath(kubeconfig)
			if err != nil {
				return err
			}
			reconciler.ClientFor = func(workspace string) (ctrlruntimeclient.Client, error) {
				return ctrlruntimeclient.New(authz.WorkspaceConfig(cfg, workspace), ctrlruntimeclient.Options{Scheme: scheme})
			}
			// Grants live in the workspaces they govern. Watch them across all
			// workspaces that bind the core export, through its endpoint slice.
			exportCfg := authz.WorkspaceConfig(cfg, exportWorkspace)
			provider, err := pathaware.New(exportCfg, endpointSlice, apiexport.Options{Scheme: scheme})
			if err != nil {
				return fmt.Errorf("creating APIExport provider: %w", err)
			}
			mgr, err := mcmanager.New(exportCfg, provider, mcmanager.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
			if err != nil {
				return fmt.Errorf("creating manager: %w", err)
			}
			if err := (&authz.GrantController{Manager: mgr, Reconciler: reconciler}).SetupWithManager(mgr); err != nil {
				return err
			}
			go func() {
				if err := mgr.Start(ctx); err != nil {
					serverErrors <- err
				}
			}()
		}
		health.SetReady(true)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			for _, workspace := range policyWorkspaces {
				if checksOnly {
					break
				}
				attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := reconciler.Policies(attempt, workspace)
				cancel()
				if err != nil {
					slog.Error("APIExportPolicy reconciliation pending", "workspace", workspace, "error", err)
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
	f.StringVar(&kubeconfig, "kcp-kubeconfig", "", "administrator kcp kubeconfig")
	f.StringVar(&backend, "backend", "rbac", "rbac or openfga")
	f.StringVar(&exportWorkspace, "export-workspace", "root:platform-mesh-system", "workspace holding the core.platform-mesh.io APIExportEndpointSlice")
	f.StringVar(&endpointSlice, "api-export-endpoint-slice-name", "core.platform-mesh.io", "APIExportEndpointSlice serving AuthorizationGrants")
	f.StringSliceVar(&policyWorkspaces, "policy-workspace", nil, "workspaces polled for APIExportPolicies")
	f.DurationVar(&interval, "poll-interval", time.Second, "APIExportPolicy reconciliation interval")
	f.StringVar(&fgaAddr, "fga-target", "localhost:8081", "PoC OpenFGA gRPC address")
	f.StringVar(&storeName, "store-name", "platform-mesh-authz-poc", "dedicated experimental store")
	f.StringVar(&listen, "listen", ":9444", "PoC webhook address")
	f.StringVar(&cert, "tls-cert", "", "webhook TLS certificate")
	f.StringVar(&key, "tls-key", "", "webhook TLS key")
	f.BoolVar(&checksOnly, "checks-only", false, "Serve checks using an existing store; do not project intent")
	f.BoolVar(&projectionOnly, "projection-only", false, "Project intent without serving authorization checks")
	rootCmd.AddCommand(command)
}
