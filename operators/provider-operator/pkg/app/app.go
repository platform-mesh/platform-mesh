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

// Package app wires the provider-operator: the scheme, the Provider and
// Connection controllers and the manager. cmd/ goes through it, and so does
// "pm start", which runs the operator inside its own process. The controllers
// stay in internal/.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	pmconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/kcpconfig"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/provider-operator/internal/controller/connection"
	"go.platform-mesh.io/provider-operator/internal/controller/provider"
	"go.platform-mesh.io/provider-operator/pkg/config"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcmulti "sigs.k8s.io/multicluster-runtime/providers/multi"

	mcapiexportprovider "github.com/kcp-dev/multicluster-provider/apiexport"
	mcclient "github.com/kcp-dev/multicluster-provider/client"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// LeaderElectionID is the lease name the operator uses for leader election.
const LeaderElectionID = "provider-operator.platform-mesh.io"

// apiExportProviderRetryPeriod is how often the operator retries reaching the
// APIExportEndpointSlice on startup.
const apiExportProviderRetryPeriod = 15 * time.Second

// Deps carries what the wiring needs besides the operator configuration.
type Deps struct {
	// Log is the operator logger. Required.
	Log *logger.Logger
	// Common is the shared service configuration (concurrency, debug label,
	// metrics, leader election, ...). nil means the zero value.
	Common *pmconfig.CommonServiceConfig
}

func (d Deps) common() *pmconfig.CommonServiceConfig {
	if d.Common == nil {
		return &pmconfig.CommonServiceConfig{}
	}
	return d.Common
}

// NewScheme returns the scheme of the operator's clients.
func NewScheme() (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		clientgoscheme.AddToScheme,
		pmprovidersv1alpha1.AddToScheme,
		kcpapisv1alpha1.AddToScheme,
		kcpcorev1alpha1.AddToScheme,
		kcptenancyv1alpha1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	return scheme, nil
}

// Run runs the operator until ctx is done. kcpCfg points at the workspace
// that holds the providers APIExportEndpointSlice (root:platform-mesh-system);
// cfg.KCP.Kubeconfig is not read, loading it is the caller's business.
// When leader election is on, the lease lives on the cluster of the default
// controller-runtime config, not in kcp.
func Run(ctx context.Context, kcpCfg *rest.Config, cfg config.OperatorConfig, deps Deps) error { // coverage-ignore
	if kcpCfg == nil {
		return errors.New("kcp rest config is required")
	}
	if deps.Log == nil {
		return errors.New("app.Deps.Log is required")
	}
	if err := errors.Join(cfg.Providers.Validate(), cfg.Connection.Validate()); err != nil {
		return err
	}
	if cfg.Connection.KCPExternalURL == "" {
		cfg.Connection.KCPExternalURL = cfg.Providers.KubeconfigServerURL
	}
	log := deps.Log
	common := deps.common()

	scheme, err := NewScheme()
	if err != nil {
		return fmt.Errorf("building scheme: %w", err)
	}

	var tlsOpts []func(*tls.Config)
	if !common.EnableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) {
			log.Info().Msg("disabling http/2")
			c.NextProtos = []string{"http/1.1"}
		})
	}

	// A copy: the caller may share its config with others.
	kcpCfg = rest.CopyConfig(kcpCfg)
	kcpCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return otelhttp.NewTransport(rt)
	})

	// provider-operator creates the provider workspaces (under root:providers:<name>)
	// by reaching through front-proxy. So we need this admin-like kcp kubeconfig :C
	// TODO: improve!
	kcpRootCfg, err := kcpconfig.Root(kcpCfg)
	if err != nil {
		return fmt.Errorf("deriving the kcp base config: %w", err)
	}
	kcpHTTPClient, err := rest.HTTPClientFor(kcpRootCfg)
	if err != nil {
		return fmt.Errorf("creating kcp HTTP client: %w", err)
	}
	kcpAdminClient, err := mcclient.New(kcpRootCfg, ctrlruntimeclient.Options{Scheme: scheme, HTTPClient: kcpHTTPClient})
	if err != nil {
		return fmt.Errorf("creating kcp client: %w", err)
	}

	// Leases live on the cluster the operator runs in, not in kcp.
	var leaderElectionCfg *rest.Config
	if common.LeaderElectionEnabled {
		if leaderElectionCfg, err = ctrl.GetConfig(); err != nil {
			return fmt.Errorf("loading the config for leader election: %w", err)
		}
	}

	// One apiexport provider per APIExport the operator serves, behind a
	// multi-provider. The controllers filter the clusters by provider name.
	multiProvider := mcmulti.New(mcmulti.Options{Separator: config.ProviderSeparator})
	apiExportSlices := map[string]string{
		config.ProvidersProviderName: cfg.Providers.APIExportEndpointSliceName,
	}
	if cfg.Connection.Enabled {
		apiExportSlices[config.ConnectionsProviderName] = cfg.Connection.APIExportEndpointSliceName
	}
	for providerName, sliceName := range apiExportSlices {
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
			return fmt.Errorf("creating apiexport provider for %s: %w", sliceName, err)
		}
		if err := multiProvider.AddProvider(providerName, apiExportProvider); err != nil {
			return fmt.Errorf("adding apiexport provider %s: %w", providerName, err)
		}
	}

	mgr, err := mcmanager.New(kcpCfg, multiProvider, mcmanager.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress:   common.Metrics.BindAddress,
			SecureServing: common.Metrics.Secure,
			TLSOpts:       tlsOpts,
		},
		BaseContext:                   func() context.Context { return ctx },
		HealthProbeBindAddress:        common.HealthProbeBindAddress,
		LeaderElection:                common.LeaderElectionEnabled,
		LeaderElectionID:              LeaderElectionID,
		LeaderElectionReleaseOnCancel: true,
		LeaderElectionConfig:          leaderElectionCfg,
	})
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	providerController, err := provider.NewController(mgr, kcpAdminClient, provider.Options{
		FrontProxyURL:           cfg.Providers.KubeconfigServerURL,
		TokenExpiration:         cfg.Providers.KubeconfigTokenExpiration,
		MaxConcurrentReconciles: common.MaxConcurrentReconciles,
		DebugLabelValue:         common.DebugLabelValue,
	})
	if err != nil {
		return fmt.Errorf("creating Provider controller: %w", err)
	}
	if err := providerController.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up controller %s: %w", provider.ControllerName, err)
	}

	if cfg.Connection.Enabled {
		connectionController, err := connection.NewController(mgr, &cfg.Connection)
		if err != nil {
			return fmt.Errorf("creating Connection controller: %w", err)
		}
		if err := connectionController.SetupWithManager(mgr, common); err != nil {
			return fmt.Errorf("setting up controller %s: %w", connection.ControllerName, err)
		}
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("setting up health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return fmt.Errorf("setting up ready check: %w", err)
	}

	log.Info().Msg("starting manager")
	return mgr.Start(ctx)
}
