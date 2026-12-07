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
	multi "sigs.k8s.io/multicluster-runtime/providers/multi"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
)

func init() {
	var kubeconfig, backend, fgaAddr, objectType, healthAddr, exportWorkspace, endpointSlice string
	var policyWorkspaces []string
	var interval time.Duration
	command := &cobra.Command{Use: "authz", Short: "Experimental RoleAssignment projector", RunE: func(cmd *cobra.Command, args []string) error {
		if backend != "rbac" && backend != "openfga" {
			return fmt.Errorf("backend must be rbac or openfga")
		}
		if interval <= 0 {
			return fmt.Errorf("poll interval must be positive")
		}
		ctx := ctrl.SetupSignalHandler()
		reconciler := &authz.Reconciler{Backend: backend}
		serverErrors := make(chan error, 2)
		if backend == "openfga" {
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
		cfg, err := getKubeconfigFromPath(kubeconfig)
		if err != nil {
			return err
		}
		reconciler.ClientFor = func(workspace string) (ctrlruntimeclient.Client, error) {
			return ctrlruntimeclient.New(authz.WorkspaceConfig(cfg, workspace), ctrlruntimeclient.Options{Scheme: scheme})
		}
		// Role assignments live in the workspaces they govern. Watch them across all
		// workspaces that bind the authorization export, through its
		// endpoint slice.
		exportCfg := authz.WorkspaceConfig(cfg, exportWorkspace)
		providers := multi.New(multi.Options{Separator: "/"})
		controller := &authz.RoleAssignmentController{Reconciler: reconciler}
		exports := map[string]string{"assignments": endpointSlice}
		if backend == "rbac" {
			exports["core"] = "core.platform-mesh.io"
			exports["providers"] = "providers.platform-mesh.io"
		}
		for name, slice := range exports {
			provider, err := pathaware.New(exportCfg, slice, apiexport.Options{Scheme: scheme})
			if err != nil {
				return fmt.Errorf("creating %s APIExport provider: %w", name, err)
			}
			if err := providers.AddProvider(name, provider); err != nil {
				return err
			}
			if name == "core" {
				controller.Bindings = provider.Lister()
				// The same cache lists AccountInfos, which expand wildcard
				// APIExportPolicy expressions to accounts.
				reconciler.Accounts = provider.Lister()
			}
		}
		mgr, err := mcmanager.New(exportCfg, providers, mcmanager.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
		if err != nil {
			return fmt.Errorf("creating manager: %w", err)
		}
		controller.Manager = mgr
		if err := controller.SetupWithManager(mgr); err != nil {
			return err
		}
		go func() {
			if err := mgr.Start(ctx); err != nil {
				serverErrors <- err
			}
		}()
		health.SetReady(true)
		// With OpenFGA, pm-openfga-operator projects APIExportPolicies.
		if backend != "rbac" {
			policyWorkspaces = nil
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			for _, workspace := range policyWorkspaces {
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
	f.StringVar(&exportWorkspace, "export-workspace", "root:platform-mesh-system", "workspace holding the authorization.platform-mesh.io APIExportEndpointSlice")
	f.StringVar(&endpointSlice, "api-export-endpoint-slice-name", "authorization.platform-mesh.io", "APIExportEndpointSlice serving RoleAssignments")
	f.StringSliceVar(&policyWorkspaces, "policy-workspace", nil, "workspaces polled for APIExportPolicies (rbac backend only)")
	f.DurationVar(&interval, "poll-interval", time.Second, "APIExportPolicy reconciliation interval")
	f.StringVar(&fgaAddr, "fga-target", "localhost:8081", "OpenFGA gRPC address, the server pm-openfga-operator manages")
	f.StringVar(&objectType, "fga-object-type", authz.DefaultObjectType, "OpenFGA type of an account, as pm-openfga-operator's --fga-object-type")
	rootCmd.AddCommand(command)
}
