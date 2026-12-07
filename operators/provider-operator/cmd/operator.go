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
	"crypto/tls"
	"net/http"
	"time"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	pmcontext "go.platform-mesh.io/golang-commons/context"
	"go.platform-mesh.io/golang-commons/kcpconfig"
	"go.platform-mesh.io/golang-commons/traces"
	"go.platform-mesh.io/provider-operator/internal/config"
	"go.platform-mesh.io/provider-operator/internal/controller/connection"
	"go.platform-mesh.io/provider-operator/internal/controller/provider"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcmulti "sigs.k8s.io/multicluster-runtime/providers/multi"

	mcapiexportprovider "github.com/kcp-dev/multicluster-provider/apiexport"
	mcclient "github.com/kcp-dev/multicluster-provider/client"

	_ "k8s.io/client-go/plugin/pkg/client/auth"
)

// apiExportProviderRetryPeriod is how often the operator retries reaching the
// APIExportEndpointSlice on startup.
const apiExportProviderRetryPeriod = 15 * time.Second

var operatorCmd = &cobra.Command{
	Use:   "operator",
	Short: "run the provider-operator controller manager",
	Run:   RunController,
}

func RunController(_ *cobra.Command, _ []string) { // coverage-ignore
	ctrl.SetLogger(log.ComponentLogger("controller-runtime").Logr())

	if err := operatorCfg.Validate(); err != nil {
		log.Fatal().Err(err).Msg("invalid configuration")
	}

	log.Info().Msg("Starting provider-operator")
	defer log.Info().Msg("Shutting down provider-operator")

	ctx, _, shutdown := pmcontext.StartContext(log, operatorCfg, defaultCfg.ShutdownTimeout)
	defer shutdown()

	var tlsOpts []func(*tls.Config)
	if !defaultCfg.EnableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) {
			log.Info().Msg("disabling http/2")
			c.NextProtos = []string{"http/1.1"}
		})
	}

	if defaultCfg.Tracing.Enabled {
		traceShutdown, err := traces.InitProvider(ctx, defaultCfg.Tracing.Collector)
		if err != nil {
			log.Fatal().Err(err).Msg("unable to start gRPC-Sidecar TracerProvider")
		}
		defer func() {
			if err := traceShutdown(ctx); err != nil {
				log.Fatal().Err(err).Msg("failed to shutdown TracerProvider")
			}
		}()
	}

	// The operator works on kcp only. Its kubeconfig points at the workspace of the
	// providers APIExportEndpointSlice.
	kcpCfg, err := clientcmd.BuildConfigFromFlags("", operatorCfg.KCP.Kubeconfig)
	if err != nil {
		log.Fatal().Err(err).Str("path", operatorCfg.KCP.Kubeconfig).Msg("failed to load kcp kubeconfig")
	}
	kcpCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return otelhttp.NewTransport(rt)
	})

	// The provider workspaces are not bound to the APIExport, so the reconcilers reach
	// them by path from the kcp base URL instead of through the manager.
	kcpRootCfg, err := kcpconfig.Root(kcpCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to derive the kcp base config")
	}

	kubeconfigServerURL := operatorCfg.Providers.KubeconfigServerURL
	if kubeconfigServerURL == "" {
		kubeconfigServerURL = kcpRootCfg.Host
	}

	// One HTTP client shared by the clients of all workspaces.
	kcpHTTPClient, err := rest.HTTPClientFor(kcpRootCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to create kcp HTTP client")
	}
	kcpAdminClient, err := mcclient.New(kcpRootCfg, ctrlruntimeclient.Options{Scheme: scheme, HTTPClient: kcpHTTPClient})
	if err != nil {
		log.Fatal().Err(err).Msg("failed to create kcp client")
	}

	// Leases live on the cluster the operator runs in, not in kcp.
	var leaderElectionCfg *rest.Config
	if defaultCfg.LeaderElectionEnabled {
		if leaderElectionCfg, err = ctrl.GetConfig(); err != nil {
			log.Fatal().Err(err).Msg("failed to load the config for leader election")
		}
	}

	// Providers and Connections are served by separate APIExports, so the manager
	// runs on a multi-provider with one apiexport provider per
	// APIExportEndpointSlice. Each controller engages only the clusters of its own
	// provider, recognised by the provider-name prefix of the cluster name.
	multiProvider := mcmulti.New(mcmulti.Options{Separator: config.ProviderSeparator})

	apiExportProviders := map[string]string{
		config.ProvidersProviderName: operatorCfg.Providers.APIExportEndpointSliceName,
	}
	if operatorCfg.Connection.Enabled {
		apiExportProviders[config.ConnectionsProviderName] = operatorCfg.Connection.APIExportEndpointSliceName
	}
	for providerName, sliceName := range apiExportProviders {
		var apiExportProvider *mcapiexportprovider.Provider
		err = wait.PollUntilContextCancel(ctx, apiExportProviderRetryPeriod, true, func(context.Context) (bool, error) {
			var err error
			apiExportProvider, err = mcapiexportprovider.New(rest.CopyConfig(kcpCfg), sliceName, mcapiexportprovider.Options{
				Scheme: scheme,
			})
			if err != nil {
				log.Error().Err(err).Str("endpointslice", sliceName).Msg("failed to create apiexport provider, retrying")
			}
			return err == nil, nil
		})
		if err != nil {
			log.Fatal().Err(err).Str("endpointslice", sliceName).Msg("failed to create apiexport provider")
		}
		if err := multiProvider.AddProvider(providerName, apiExportProvider); err != nil {
			log.Fatal().Err(err).Str("provider", providerName).Msg("failed to add apiexport provider")
		}
	}

	mgr, err := mcmanager.New(kcpCfg, multiProvider, mcmanager.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress:   defaultCfg.Metrics.BindAddress,
			SecureServing: defaultCfg.Metrics.Secure,
			TLSOpts:       tlsOpts,
		},
		BaseContext:                   func() context.Context { return ctx },
		HealthProbeBindAddress:        defaultCfg.HealthProbeBindAddress,
		LeaderElection:                defaultCfg.LeaderElectionEnabled,
		LeaderElectionID:              "provider-operator.platform-mesh.io",
		LeaderElectionReleaseOnCancel: true,
		LeaderElectionConfig:          leaderElectionCfg,
	})
	if err != nil {
		log.Fatal().Err(err).Msg("unable to create manager")
	}

	providerController, err := provider.NewController(mgr, kcpAdminClient, provider.Options{
		FrontProxyURL:           kubeconfigServerURL,
		TokenExpiration:         operatorCfg.Providers.KubeconfigTokenExpiration,
		MaxConcurrentReconciles: defaultCfg.MaxConcurrentReconciles,
		DebugLabelValue:         defaultCfg.DebugLabelValue,
	})
	if err != nil {
		log.Fatal().Err(err).Msg("unable to create Provider controller")
	}
	if err := providerController.SetupWithManager(mgr); err != nil {
		log.Fatal().Err(err).Str("controller", provider.ControllerName).Msg("unable to set up controller")
	}

	if operatorCfg.Connection.Enabled {
		// Connections are served by connections.providers.platform-mesh.io, whose
		// apiexport provider was added to the multi-provider above.
		connectionController, err := connection.NewController(mgr, &operatorCfg.Connection)
		if err != nil {
			log.Fatal().Err(err).Msg("unable to create Connection controller")
		}
		if err := connectionController.SetupWithManager(mgr, defaultCfg); err != nil {
			log.Fatal().Err(err).Str("controller", connection.ControllerName).Msg("unable to set up controller")
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		log.Fatal().Err(err).Msg("unable to set up health check")
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		log.Fatal().Err(err).Msg("unable to set up ready check")
	}

	log.Info().Msg("starting manager")
	if err := mgr.Start(ctx); err != nil {
		log.Fatal().Err(err).Msg("problem running manager")
	}
}

