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
	"crypto/tls"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/sync/errgroup"

	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/pm-keycloak-operator/internal/features"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcmultiprovider "sigs.k8s.io/multicluster-runtime/providers/multi"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
)

// Role is a part of the operator that runs on a manager of its own. A
// process runs any number of them: all of them by default, or a subset when
// the roles are spread over several Deployments.
type Role string

const (
	// RoleController is the controller role, see RunController.
	RoleController Role = "controller"
)

// Leader election IDs of the roles. Each role runs on its own manager.
const (
	controllerLeaderElectionID = "pm-keycloak-operator.platform-mesh.io"
)

// AllRoles returns every role of the operator, in the order Run starts them.
func AllRoles() []Role {
	return []Role{RoleController}
}

type runFunc func(context.Context, *rest.Config, *config.Config, Deps) error

func (r Role) runFunc() runFunc {
	switch r {
	case RoleController:
		return RunController
	}
	return nil
}

// Run runs roles in this process until ctx is done or one of them fails,
// each on a manager and a leader election lease of its own.
//
// kcpCfg is the kcp rest config of every role that has none of its own in
// deps.RoleKCPConfigs. It points at the workspace that holds the
// APIExportEndpointSlices; the initializer and the terminator run against
// cfg.WorkspacePath instead, the workspace of their WorkspaceType. So the
// credentials of a rest config that several roles share must reach the
// workspaces of all of them.
//
// The first role serves the metrics and the health probes of the process:
// the metrics registry is shared, and a second manager cannot bind the same
// addresses.
func Run(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps, roles ...Role) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	if len(roles) == 0 {
		return errors.New("at least one role must be set")
	}
	for i, role := range roles {
		if role.runFunc() == nil {
			return fmt.Errorf("unknown role %q, the roles are %q", role, AllRoles())
		}
		if slices.Contains(roles[:i], role) {
			return fmt.Errorf("role %q is set twice", role)
		}
	}

	g, ctx := errgroup.WithContext(ctx)
	for i, role := range roles {
		roleDeps := deps
		if i > 0 {
			commonCfg := *deps.CommonConfig
			commonCfg.Metrics.BindAddress = "0"
			commonCfg.HealthProbeBindAddress = "0"
			roleDeps.CommonConfig = &commonCfg
		}
		roleKCPCfg := kcpCfg
		if own := deps.RoleKCPConfigs[role]; own != nil {
			roleKCPCfg = own
		}
		run := role.runFunc()
		g.Go(func() error {
			deps.Log.Info().Str("role", string(role)).Msg("starting role")
			if err := run(ctx, roleKCPCfg, cfg, roleDeps); err != nil {
				return fmt.Errorf("%s role: %w", role, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// RunController runs the controller role until ctx is done: the
// IdentityProviderConfiguration and Invite controllers, the controller that
// keeps the identity setup of initialized organizations current and, when
// enabled, the validating webhook.
//
// kcpCfg is a kcp rest config that points at the workspace holding the
// keycloak and core APIExportEndpointSlices (with LegacyAPIs also the system
// one) named in cfg.APIExportEndpointSlices. deps.KeycloakProvider and
// deps.RestConfig are set here.
func RunController(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	log := deps.Log
	scheme := NewScheme()

	mgrOpts, err := managerOptions(ctx, scheme, controllerLeaderElectionID, deps)
	if err != nil {
		return err
	}
	mgrOpts.WebhookServer = webhook.NewServer(webhook.Options{
		TLSOpts: []func(*tls.Config){disableHTTP2(deps)},
		CertDir: cfg.Webhooks.CertDir,
		Port:    cfg.Webhooks.Port,
	})

	// IdentityProviderConfigurations, Invites and LogicalClusters are served
	// through keycloak.platform-mesh.io, AccountInfos (and the legacy Invites)
	// through core.platform-mesh.io, the legacy IdentityProviderConfigurations
	// through system.platform-mesh.io.
	providers := map[string]string{
		config.KeycloakProviderName: cfg.APIExportEndpointSlices.KeycloakPlatformMeshIO,
		config.CoreProviderName:     cfg.APIExportEndpointSlices.CorePlatformMeshIO,
	}
	if cfg.FeatureEnabled(features.LegacyAPIs) {
		providers[config.SystemProviderName] = cfg.APIExportEndpointSlices.SystemPlatformMeshIO
	}
	multiProvider := mcmultiprovider.New(mcmultiprovider.Options{Separator: config.ProviderSeparator})

	mgr, err := mcmanager.New(kcpCfg, multiProvider, mgrOpts)
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}
	var keycloakProvider *pathaware.Provider
	for name, slice := range providers {
		provider, err := pathaware.New(kcpCfg, slice, apiexport.Options{Scheme: scheme})
		if err != nil {
			return fmt.Errorf("creating %s provider: %w", name, err)
		}
		if err := multiProvider.AddProvider(name, provider); err != nil {
			return fmt.Errorf("adding %s provider: %w", name, err)
		}
		if name == config.KeycloakProviderName {
			keycloakProvider = provider
		}
	}

	if deps.RuntimeClient, err = runtimeClient(scheme, deps); err != nil {
		return err
	}
	deps.KeycloakProvider = keycloakProvider.Provider.Provider
	deps.RestConfig = kcpCfg
	if err := SetupOperatorControllers(ctx, mgr, cfg, deps); err != nil {
		return fmt.Errorf("setting up controllers: %w", err)
	}

	log.Info().Msg("starting controller manager")
	return start(ctx, mgr)
}

// prepare validates the arguments common to the Run functions and defaults deps.CommonConfig.
func prepare(kcpCfg *rest.Config, cfg *config.Config, deps *Deps) error {
	if kcpCfg == nil {
		return errors.New("kcp rest config must be set")
	}
	if cfg == nil {
		return errors.New("config must be set")
	}
	if deps.Log == nil {
		return errors.New("deps.Log must be set")
	}
	if deps.CommonConfig == nil {
		deps.CommonConfig = platformeshconfig.NewDefaultConfig()
	}
	return nil
}

func disableHTTP2(deps Deps) func(*tls.Config) {
	return func(c *tls.Config) {
		deps.Log.Info().Msg("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}
}

// managerOptions returns the manager options of a role. The runtime cluster
// is reached for leader election.
func managerOptions(ctx context.Context, scheme *runtime.Scheme, leaderElectionID string, deps Deps) (manager.Options, error) {
	commonCfg := deps.CommonConfig
	opts := manager.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress: commonCfg.Metrics.BindAddress,
			TLSOpts:     []func(*tls.Config){disableHTTP2(deps)},
		},
		HealthProbeBindAddress: commonCfg.HealthProbeBindAddress,
		LeaderElection:         commonCfg.LeaderElectionEnabled,
		LeaderElectionID:       leaderElectionID,
		BaseContext:            func() context.Context { return ctx },
	}
	if commonCfg.LeaderElectionEnabled {
		inClusterCfg, err := rest.InClusterConfig()
		if err != nil {
			return opts, fmt.Errorf("creating in-cluster config: %w", err)
		}
		opts.LeaderElectionConfig = inClusterCfg
	}
	return opts, nil
}

// runtimeClient returns deps.RuntimeClient or, when that is nil, a client of
// the cluster the process runs in.
func runtimeClient(scheme *runtime.Scheme, deps Deps) (ctrlruntimeclient.Client, error) {
	if deps.RuntimeClient != nil {
		return deps.RuntimeClient, nil
	}
	k8sCfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("getting the config of the runtime cluster: %w", err)
	}
	c, err := ctrlruntimeclient.New(k8sCfg, ctrlruntimeclient.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("creating the client of the runtime cluster: %w", err)
	}
	return c, nil
}

// start adds the health checks to mgr and runs it until ctx is done.
func start(ctx context.Context, mgr mcmanager.Manager) error {
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("setting up health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return fmt.Errorf("setting up ready check: %w", err)
	}
	return mgr.Start(ctx)
}
