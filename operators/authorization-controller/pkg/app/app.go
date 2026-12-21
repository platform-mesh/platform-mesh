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

package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/authorization-controller/internal/authz"
	"go.platform-mesh.io/golang-commons/kcpconfig"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	multi "sigs.k8s.io/multicluster-runtime/providers/multi"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// DefaultObjectType is the default OpenFGA object type for accounts.
const DefaultObjectType = authz.DefaultObjectType

// Config configures a standalone or embedded authorization controller.
type Config struct {
	Backend          pmauthorization.Backend
	FGAAddress       string
	ObjectType       string
	HealthAddr       string
	ExportWorkspace  string
	EndpointSlice    string
	ImportWorkspaces []pmauthorization.LegacyWorkspace
}

// exportSource names an APIExport provider, its endpoint slice and the identity
// it is reached with.
type exportSource struct {
	name, slice string
	cfg         *rest.Config
}

// exportClients returns per-workspace clients through an APIExport provider.
// Clients are uncached, so CreateOrUpdate never acts on a stale read, and
// built once per workspace.
func exportClients(ctx context.Context, scheme *runtime.Scheme, provider *pathaware.Provider) authz.ClientFor {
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

// Run reconciles account authorization through the configured export clients.
func Run(ctx context.Context, cfg, readCfg *rest.Config, o Config, fgaClient fga.OpenFGAServiceClient) error {
	if _, err := pmauthorization.ParseBackend(string(o.Backend)); err != nil {
		return err
	}
	if o.ExportWorkspace == "" {
		o.ExportWorkspace = "root:platform-mesh-system"
	}
	if o.EndpointSlice == "" {
		o.EndpointSlice = pmauthorization.GroupName
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(pmcorev1alpha1.AddToScheme(scheme))
	utilruntime.Must(pmprovidersv1alpha1.AddToScheme(scheme))
	utilruntime.Must(kcpapisv1alpha1.AddToScheme(scheme))
	utilruntime.Must(kcpapisv1alpha2.AddToScheme(scheme))
	utilruntime.Must(kcpcorev1alpha1.AddToScheme(scheme))
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(scheme))
	reconciler := &authz.AccountReconciler{Backend: o.Backend}
	serverErrors := make(chan error, 2)
	if o.Backend == pmauthorization.BackendOpenFGA {
		// Role assignments are written into the stores pm-openfga-operator manages;
		// pm-openfga-authz-webhook decides on them.
		if fgaClient == nil {
			conn, err := grpc.NewClient(o.FGAAddress, grpc.WithTransportCredentials(insecure.NewCredentials()))
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			fgaClient = fga.NewOpenFGAServiceClient(conn)
		}
		reconciler.FGA = authz.NewFGA(fgaClient, o.ObjectType)
	}
	health := &authz.Health{}
	if o.HealthAddr != "" {
		healthServer := &http.Server{Addr: o.HealthAddr, Handler: health.Handler(), ReadHeaderTimeout: 5 * time.Second}
		go func() { serverErrors <- healthServer.ListenAndServe() }()
		defer func() {
			health.SetReady(false)
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = healthServer.Shutdown(shutdown)
		}()
	}
	exportCfg, err := kcpconfig.ForWorkspace(cfg, o.ExportWorkspace)
	if err != nil {
		return err
	}
	readExportCfg, err := kcpconfig.ForWorkspace(readCfg, o.ExportWorkspace)
	if err != nil {
		return err
	}
	exports := []exportSource{
		// The authorization export claims labelled account RBAC.
		{"assignments", o.EndpointSlice, exportCfg},
		{"core", "core.platform-mesh.io", readExportCfg},
	}
	if o.Backend == pmauthorization.BackendKube {
		exports = append(exports,
			exportSource{"providers", "providers.platform-mesh.io", readExportCfg},
			exportSource{"policies", pmauthorization.PolicyExportName, exportCfg})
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
		Authorization: exportClients(ctx, scheme, byName["assignments"]),
		Core:          exportClients(ctx, scheme, byName["core"]),
		Providers:     unavailable("providers.platform-mesh.io"),
	}
	// AccountInfos expand wildcard APIExportPolicy expressions and find
	// an account's children.
	reconciler.Accounts = byName["core"].Lister()
	if o.Backend == pmauthorization.BackendKube {
		reconciler.Workspaces.Providers = exportClients(ctx, scheme, byName["providers"])
		reconciler.Bindings = byName["core"].Lister()
	}
	mgr, err := mcmanager.New(exportCfg, providers, mcmanager.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}
	if len(o.ImportWorkspaces) > 0 {
		go func() { serverErrors <- mgr.Start(ctx) }()
		return runImport(ctx, fgaClient, reconciler.Workspaces, o, serverErrors)
	}
	accountStarted := make(chan struct{})
	started := []<-chan struct{}{accountStarted}
	if err := reconciler.SetupWithManager(mgr, func() { close(accountStarted) }); err != nil {
		return err
	}
	if o.Backend == pmauthorization.BackendKube {
		policies := &authz.APIExportPolicyReconciler{
			System:        exportClients(ctx, scheme, byName["policies"]),
			Authorization: reconciler.Workspaces.Authorization,
			Accounts:      reconciler.Accounts,
			Policies:      byName["policies"].Lister(),
		}
		policyStarted := make(chan struct{})
		started = append(started, policyStarted)
		if err := policies.SetupWithManager(mgr, func() { close(policyStarted) }); err != nil {
			return err
		}
	}
	go func() { serverErrors <- mgr.Start(ctx) }()
	if o.HealthAddr != "" {
		go func() {
			if waitForWatches(ctx, scheme, exports, byName, started) == nil {
				health.SetReady(true)
			}
		}()
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-serverErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func runImport(ctx context.Context, client fga.OpenFGAServiceClient, workspaces authz.Workspaces, opts Config, serverErrors <-chan error) error {
	results := make(chan error, 1)
	go func() {
		results <- authz.ImportLegacyRoleAssignments(ctx, client, opts.ObjectType, workspaces, opts.ImportWorkspaces)
	}()
	select {
	case err := <-results:
		return err
	case err := <-serverErrors:
		if err == nil {
			return fmt.Errorf("workspace providers stopped before the legacy role assignment import finished")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
