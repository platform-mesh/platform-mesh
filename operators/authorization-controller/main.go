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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	fga "github.com/openfga/api/proto/openfga/v1"
	"github.com/spf13/cobra"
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
	"k8s.io/client-go/tools/clientcmd"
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
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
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
	f.StringVar(&o.kubeconfig, "kcp-kubeconfig", "", "scoped kcp kubeconfig with content access to the authorization and system APIExports")
	f.StringVar(&o.readKubeconfig, "kcp-read-kubeconfig", "", "scoped kcp kubeconfig with read-only content access to the core and providers APIExports")
	f.StringVar(&o.backendName, "authorization-backend", string(pmauthorization.BackendOpenFGA), "account authorization backend (openfga or kube)")
	f.StringVar(&o.exportWorkspace, "export-workspace", "root:platform-mesh-system", "workspace holding the APIExportEndpointSlices")
	f.StringVar(&o.endpointSlice, "api-export-endpoint-slice-name", "authorization.platform-mesh.io", "APIExportEndpointSlice claiming labelled RBAC")
	f.StringVar(&o.fgaAddr, "fga-target", "localhost:8081", "OpenFGA gRPC address, the server pm-openfga-operator manages")
	f.StringVar(&o.objectType, "fga-object-type", authz.DefaultObjectType, "OpenFGA type of an account, as pm-openfga-operator's --fga-object-type")
	f.StringVar(&o.importWorkspaceFile, "import-legacy-workspace-file", "", "JSON inventory of account workspaces and stores for the legacy grant import")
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
		return fmt.Errorf("legacy grants can only be imported from OpenFGA")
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

func run(ctx context.Context, o options) error {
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
	reconciler := &authz.AccountReconciler{Backend: o.backend}
	serverErrors := make(chan error, 2)
	var fgaClient fga.OpenFGAServiceClient
	if o.backend == pmauthorization.BackendOpenFGA {
		// Role assignments are written into the stores pm-openfga-operator manages;
		// pm-openfga-authz-webhook decides on them.
		conn, err := grpc.NewClient(o.fgaAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		fgaClient = fga.NewOpenFGAServiceClient(conn)
		reconciler.FGA = authz.NewFGA(fgaClient, o.objectType)
	}
	health := &authz.Health{}
	healthServer := &http.Server{Addr: o.healthAddr, Handler: health.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { serverErrors <- healthServer.ListenAndServe() }()
	defer func() {
		health.SetReady(false)
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = healthServer.Shutdown(shutdown)
	}()
	// Two scoped identities, no kcp admin: each reaches workspaces only
	// through the virtual workspaces of the APIExports it was granted.
	cfg, err := clientcmd.BuildConfigFromFlags("", o.kubeconfig)
	if err != nil {
		return err
	}
	readCfg, err := clientcmd.BuildConfigFromFlags("", o.readKubeconfig)
	if err != nil {
		return err
	}
	exportCfg, err := kcpconfig.ForWorkspace(cfg, o.exportWorkspace)
	if err != nil {
		return err
	}
	readExportCfg, err := kcpconfig.ForWorkspace(readCfg, o.exportWorkspace)
	if err != nil {
		return err
	}
	exports := []exportSource{
		// The authorization export claims labelled account RBAC.
		{"assignments", o.endpointSlice, exportCfg},
		{"core", "core.platform-mesh.io", readExportCfg},
	}
	if o.backend == pmauthorization.BackendKube {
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
		Authorization: exportClients(ctx, scheme, byName["assignments"]),
		Core:          exportClients(ctx, scheme, byName["core"]),
		Providers:     unavailable("providers.platform-mesh.io"),
	}
	// AccountInfos expand wildcard APIExportPolicy expressions and find
	// an account's children.
	reconciler.Accounts = byName["core"].Lister()
	if o.backend == pmauthorization.BackendKube {
		reconciler.Workspaces.Providers = exportClients(ctx, scheme, byName["providers"])
		reconciler.Bindings = byName["core"].Lister()
	}
	mgr, err := mcmanager.New(exportCfg, providers, mcmanager.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}
	if len(o.importWorkspaces) > 0 {
		go func() { serverErrors <- mgr.Start(ctx) }()
		return runImport(ctx, fgaClient, reconciler.Workspaces, o, serverErrors)
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return err
	}
	if o.backend == pmauthorization.BackendKube {
		policies := &authz.APIExportPolicyReconciler{
			System:        exportClients(ctx, scheme, byName["system"]),
			Authorization: reconciler.Workspaces.Authorization,
			Accounts:      reconciler.Accounts,
			Policies:      byName["system"].Lister(),
		}
		if err := policies.SetupWithManager(mgr); err != nil {
			return err
		}
	}
	go func() { serverErrors <- mgr.Start(ctx) }()
	health.SetReady(true)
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

func runImport(ctx context.Context, client fga.OpenFGAServiceClient, workspaces authz.Workspaces, opts options, serverErrors <-chan error) error {
	results := make(chan error, 1)
	go func() {
		results <- authz.ImportLegacyGrants(ctx, client, opts.objectType, workspaces, opts.importWorkspaces)
	}()
	select {
	case err := <-results:
		return err
	case err := <-serverErrors:
		if err == nil {
			return fmt.Errorf("workspace providers stopped before the legacy grant import finished")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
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
			return run(ctrl.SetupSignalHandler(), opts)
		},
	}
	opts.addFlags(command)
	cobra.CheckErr(command.Execute())
}
