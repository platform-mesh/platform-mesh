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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/kcpconfig"
	"go.platform-mesh.io/golang-commons/logger"
	iclient "go.platform-mesh.io/pm-authentication-operator/internal/client"
	"go.platform-mesh.io/pm-authentication-operator/internal/controller"
	"go.platform-mesh.io/pm-authentication-operator/internal/predicates"
	"go.platform-mesh.io/pm-authentication-operator/internal/terminatingworkspaces"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	"github.com/kcp-dev/multicluster-provider/initializingworkspaces"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// NewScheme returns the scheme the managers use.
func NewScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(kcptenancyv1alpha1.AddToScheme(s))
	utilruntime.Must(kcpcorev1alpha1.AddToScheme(s))
	utilruntime.Must(kcpapisv1alpha1.AddToScheme(s))
	utilruntime.Must(kcpapisv1alpha2.AddToScheme(s))
	utilruntime.Must(pmcorev1alpha1.AddToScheme(s))
	return s
}

// Deps are the dependencies of the roles beyond the kcp rest config and the
// operator config.
type Deps struct {
	// Log is the operator logger.
	Log *logger.Logger
	// CommonConfig is the shared service config (concurrency, debug label,
	// leader election, metrics). NewDefaultConfig is used when nil.
	CommonConfig *platformeshconfig.CommonServiceConfig
}

// Role is a part of the operator that runs on a manager of its own. A
// process runs any number of them: all of them by default, or a subset when
// the roles are spread over several Deployments.
type Role string

const (
	// RoleController is the controller role, see RunController.
	RoleController Role = "controller"
	// RoleInitializer is the initializer role, see RunInitializer.
	RoleInitializer Role = "initializer"
	// RoleTerminator is the terminator role, see RunTerminator.
	RoleTerminator Role = "terminator"
)

// Leader election IDs of the roles. Each role runs on its own manager.
const (
	controllerLeaderElectionID  = "pm-authentication-operator.platform-mesh.io"
	initializerLeaderElectionID = "pm-authentication-operator-initializer.platform-mesh.io"
	terminatorLeaderElectionID  = "pm-authentication-operator-terminator.platform-mesh.io"
)

// AllRoles returns every role of the operator, in the order Run starts them.
func AllRoles() []Role {
	return []Role{RoleController, RoleInitializer, RoleTerminator}
}

type runFunc func(context.Context, *rest.Config, *config.Config, Deps) error

func (r Role) runFunc() runFunc {
	switch r {
	case RoleController:
		return RunController
	case RoleInitializer:
		return RunInitializer
	case RoleTerminator:
		return RunTerminator
	}
	return nil
}

// Run runs roles in this process until ctx is done or one of them fails,
// each on a manager and a leader election lease of its own.
//
// kcpCfg is one kcp rest config for all of them. It points at the workspace
// that holds the core APIExportEndpointSlice; the initializer and the terminator
// run against cfg.WorkspacePath instead, the workspace of their
// WorkspaceType. So the credentials of kcpCfg must reach both.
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
		run := role.runFunc()
		g.Go(func() error {
			deps.Log.Info().Str("role", string(role)).Msg("starting role")
			if err := run(ctx, kcpCfg, cfg, roleDeps); err != nil {
				return fmt.Errorf("%s role: %w", role, err)
			}
			return nil
		})
	}
	return g.Wait()
}

// RunController runs the controller role until ctx is done: it keeps the
// authentication configuration of every organization in step with the OIDC
// information in the organization's AccountInfo.
//
// kcpCfg is a kcp rest config that points at the workspace holding the core
// APIExportEndpointSlice named in cfg.CoreAPIExportEndpointSlice. Its
// credentials must also reach root:orgs, where the configurations live.
func RunController(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	scheme := NewScheme()

	mgrOpts, err := managerOptions(ctx, scheme, controllerLeaderElectionID, deps)
	if err != nil {
		return err
	}
	provider, err := pathaware.New(kcpCfg, cfg.CoreAPIExportEndpointSlice, apiexport.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating core provider: %w", err)
	}
	mgr, err := mcmanager.New(kcpCfg, provider, mgrOpts)
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	kcpClientGetter := iclient.NewConfigSchemeKCPClientGetter(kcpCfg, scheme)
	reconciler := controller.NewAccountInfoReconciler(deps.Log, mgr, kcpClientGetter, *cfg)
	if err := reconciler.SetupWithManager(mgr, deps.CommonConfig); err != nil {
		return fmt.Errorf("setting up AccountInfo controller: %w", err)
	}

	deps.Log.Info().Msg("starting controller manager")
	return start(ctx, mgr)
}

// RunInitializer runs the initializer role until ctx is done: it creates the
// authentication configuration of the organization workspaces that carry the initializer of the
// cfg.WorkspaceTypeName WorkspaceType and removes the initializer from them.
//
// kcpCfg is a kcp rest config; the WorkspaceType is looked up in the
// workspace cfg.WorkspacePath, whatever workspace kcpCfg points at.
func RunInitializer(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	kcpCfg, err := kcpconfig.ForWorkspace(kcpCfg, cfg.WorkspacePath)
	if err != nil {
		return err
	}
	scheme := NewScheme()

	mgrOpts, err := managerOptions(ctx, scheme, initializerLeaderElectionID, deps)
	if err != nil {
		return err
	}
	provider, err := initializingworkspaces.New(kcpCfg, cfg.WorkspaceTypeName, initializingworkspaces.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating initializingworkspaces provider: %w", err)
	}
	mgr, err := mcmanager.New(kcpCfg, provider, mgrOpts)
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	kcpClientGetter := iclient.NewConfigSchemeKCPClientGetter(kcpCfg, scheme)
	orgReconciler, err := controller.NewOrgLogicalClusterController(deps.Log, kcpClientGetter, *cfg, mgr, controller.ControllerOptions{
		Name:            "OrgLogicalClusterInitializer",
		InitializerName: cfg.InitializerName(),
	})
	if err != nil {
		return fmt.Errorf("creating OrgLogicalClusterInitializer: %w", err)
	}
	if err := orgReconciler.SetupWithManager(mgr, deps.CommonConfig, predicates.LogicalClusterIsAccountTypeOrg()); err != nil {
		return fmt.Errorf("setting up OrgLogicalClusterInitializer: %w", err)
	}

	deps.Log.Info().Msg("starting initializer manager")
	return start(ctx, mgr)
}

// RunTerminator runs the terminator role until ctx is done: it removes the
// authentication configuration of the organization workspaces in deletion that carry the terminator of
// the cfg.WorkspaceTypeName WorkspaceType and removes the terminator from
// them.
//
// kcpCfg is a kcp rest config; the WorkspaceType is looked up in the
// workspace cfg.WorkspacePath, whatever workspace kcpCfg points at.
func RunTerminator(ctx context.Context, kcpCfg *rest.Config, cfg *config.Config, deps Deps) error {
	if err := prepare(kcpCfg, cfg, &deps); err != nil {
		return err
	}
	kcpCfg, err := kcpconfig.ForWorkspace(kcpCfg, cfg.WorkspacePath)
	if err != nil {
		return err
	}
	scheme := NewScheme()

	mgrOpts, err := managerOptions(ctx, scheme, terminatorLeaderElectionID, deps)
	if err != nil {
		return err
	}
	provider, err := terminatingworkspaces.New(kcpCfg, cfg.WorkspaceTypeName, terminatingworkspaces.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating terminatingworkspaces provider: %w", err)
	}
	mgr, err := mcmanager.New(kcpCfg, provider, mgrOpts)
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	kcpClientGetter := iclient.NewConfigSchemeKCPClientGetter(kcpCfg, scheme)
	orgReconciler, err := controller.NewOrgLogicalClusterController(deps.Log, kcpClientGetter, *cfg, mgr, controller.ControllerOptions{
		Name:           "OrgLogicalClusterTerminator",
		TerminatorName: cfg.TerminatorName(),
	})
	if err != nil {
		return fmt.Errorf("creating OrgLogicalClusterTerminator: %w", err)
	}
	if err := orgReconciler.SetupWithManager(mgr, deps.CommonConfig, predicates.LogicalClusterIsAccountTypeOrg()); err != nil {
		return fmt.Errorf("setting up OrgLogicalClusterTerminator: %w", err)
	}

	deps.Log.Info().Msg("starting terminator manager")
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
