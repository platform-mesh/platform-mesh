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

// Package bindings manages the APIBindings of the workspaces of the
// platform from APIBindingRules.
//
// A workspace is managed once it binds bindings.core.platform-mesh.io.
// Workspaces of a WorkspaceType that extends root:bindings are enrolled
// when they are created: the initializer of that type holds them until they
// bind the APIExport and everything the rules require. After that, and for
// every workspace that was enrolled some other way, the workspaces are
// reached through the virtual workspace of the APIExport and kept at what
// the rules ask for.
package bindings

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/kcpconfig"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	"github.com/kcp-dev/multicluster-provider/initializingworkspaces"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// DefaultSystemWorkspace is the workspace of the APIBindingRules and of
	// the bindings.core.platform-mesh.io APIExport.
	DefaultSystemWorkspace = "root:platform-mesh-system"
	// DefaultTypeWorkspace is the workspace of the bindings WorkspaceType.
	DefaultTypeWorkspace = "root"
	// DefaultResync is how often a workspace is synced when nothing in it
	// changes.
	DefaultResync = 30 * time.Second

	// startRetry is how long to wait before looking again for the
	// WorkspaceType or the APIExportEndpointSlice the controllers start on.
	startRetry = 10 * time.Second
	// ruleStatusPeriod is how often the conditions of the rules, Valid and
	// ExportsFound, are brought up to date.
	ruleStatusPeriod = 30 * time.Second
)

// Options configure Run.
type Options struct {
	// SystemWorkspace is the workspace of the APIBindingRules and of the
	// bindings.core.platform-mesh.io APIExport with its
	// APIExportEndpointSlice. Empty: DefaultSystemWorkspace.
	SystemWorkspace string
	// TypeWorkspace is the workspace of the bindings WorkspaceType. Empty:
	// DefaultTypeWorkspace.
	TypeWorkspace string
	// NormalizeNames renames managed APIBindings to the name of their
	// APIExport.
	NormalizeNames bool
	// Resync is how often a workspace is synced when nothing in it changes.
	// Zero: DefaultResync.
	Resync time.Duration
	// MaxConcurrentReconciles of each controller. Zero: one.
	MaxConcurrentReconciles int
	// LeaderElection, when set, makes each controller run on the replica
	// that holds its lease in the cluster of LeaderElectionConfig.
	LeaderElection       bool
	LeaderElectionConfig *rest.Config
}

func (o *Options) complete() {
	if o.SystemWorkspace == "" {
		o.SystemWorkspace = DefaultSystemWorkspace
	}
	if o.TypeWorkspace == "" {
		o.TypeWorkspace = DefaultTypeWorkspace
	}
	if o.Resync <= 0 {
		o.Resync = DefaultResync
	}
}

// AddToScheme registers what the controllers read and write.
func AddToScheme(s *runtime.Scheme) error {
	for _, add := range []func(*runtime.Scheme) error{
		pmcorev1alpha1.AddToScheme,
		// The APIExportEndpointSlice the provider starts on.
		kcpapisv1alpha1.AddToScheme,
		kcpapisv1alpha2.AddToScheme,
		kcpcorev1alpha1.AddToScheme,
		kcptenancyv1alpha1.AddToScheme,
	} {
		if err := add(s); err != nil {
			return err
		}
	}
	return nil
}

// Run runs the initializer of the bindings WorkspaceType and the controller
// of the enrolled workspaces until ctx is done.
//
// kcpCfg is a kcp rest config; its path is ignored. Its identity has to
// serve the initializer of the WorkspaceType, use the virtual workspace of
// the APIExport, bind the APIExports the rules name, and read those
// APIExports and the WorkspaceTypes of the workspaces.
func Run(ctx context.Context, kcpCfg *rest.Config, opts Options) error {
	if kcpCfg == nil {
		return errors.New("kcp rest config is required")
	}
	opts.complete()

	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		return fmt.Errorf("building scheme: %w", err)
	}
	platform := NewKCPPlatform(kcpCfg, scheme, opts.SystemWorkspace)
	engine := &Engine{Platform: platform, System: opts.SystemWorkspace, NormalizeNames: opts.NormalizeNames}

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return runInitializer(ctx, kcpCfg, scheme, platform, engine, opts) })
	g.Go(func() error { return runWorkspaces(ctx, kcpCfg, scheme, engine, opts) })
	g.Go(func() error { return runRuleStatus(ctx, platform) })
	return g.Wait()
}

// runInitializer serves the initializer of the bindings WorkspaceType.
func runInitializer(ctx context.Context, kcpCfg *rest.Config, scheme *runtime.Scheme, platform *KCPPlatform, engine *Engine, opts Options) error {
	cfg, err := kcpconfig.ForWorkspace(kcpCfg, opts.TypeWorkspace)
	if err != nil {
		return err
	}
	// The WorkspaceType is installed by somebody else, possibly later.
	provider, err := retry(ctx, "the bindings WorkspaceType", func() (multicluster.Provider, error) {
		return initializingworkspaces.New(cfg, pmcorev1alpha1.BindingsWorkspaceTypeName, initializingworkspaces.Options{Scheme: scheme})
	})
	if err != nil {
		return err
	}
	mgr, err := mcmanager.New(cfg, provider, managerOptions(ctx, scheme, opts, "bindings-initializer.core.platform-mesh.io"))
	if err != nil {
		return fmt.Errorf("creating the manager of the bindings initializer: %w", err)
	}
	r := &InitializerReconciler{
		mgr:         mgr,
		engine:      engine,
		initializer: kcpcorev1alpha1.LogicalClusterInitializer(opts.TypeWorkspace + ":" + pmcorev1alpha1.BindingsWorkspaceTypeName),
		workspace:   platform.NewClient,
	}
	if err := r.SetupWithManager(mgr, opts.MaxConcurrentReconciles); err != nil {
		return fmt.Errorf("setting up the bindings initializer: %w", err)
	}
	log.FromContext(ctx).Info("Starting the bindings initializer", "initializer", r.initializer)
	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("running the bindings initializer: %w", err)
	}
	return nil
}

// runWorkspaces keeps the enrolled workspaces at what the rules ask for.
func runWorkspaces(ctx context.Context, kcpCfg *rest.Config, scheme *runtime.Scheme, engine *Engine, opts Options) error {
	cfg, err := kcpconfig.ForWorkspace(kcpCfg, opts.SystemWorkspace)
	if err != nil {
		return err
	}
	provider, err := retry(ctx, "the APIExportEndpointSlice "+pmcorev1alpha1.BindingsExportName, func() (multicluster.Provider, error) {
		return pathaware.New(cfg, pmcorev1alpha1.BindingsExportName, apiexport.Options{Scheme: scheme})
	})
	if err != nil {
		return err
	}
	mgr, err := mcmanager.New(cfg, provider, managerOptions(ctx, scheme, opts, "bindings.core.platform-mesh.io"))
	if err != nil {
		return fmt.Errorf("creating the manager of the bindings controller: %w", err)
	}
	r := &WorkspaceReconciler{mgr: mgr, engine: engine, resync: opts.Resync}
	if err := r.SetupWithManager(mgr, opts.MaxConcurrentReconciles); err != nil {
		return fmt.Errorf("setting up the bindings controller: %w", err)
	}
	log.FromContext(ctx).Info("Starting the bindings controller", "normalizeNames", engine.NormalizeNames, "resync", opts.Resync)
	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("running the bindings controller: %w", err)
	}
	return nil
}

// managerOptions returns the options of a manager that serves no metrics
// and no probes of its own: the process has a manager that does.
func managerOptions(ctx context.Context, scheme *runtime.Scheme, opts Options, leaderElectionID string) mcmanager.Options {
	return mcmanager.Options{
		Scheme:                        scheme,
		Metrics:                       metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress:        "0",
		BaseContext:                   func() context.Context { return ctx },
		LeaderElection:                opts.LeaderElection,
		LeaderElectionID:              leaderElectionID,
		LeaderElectionConfig:          opts.LeaderElectionConfig,
		LeaderElectionReleaseOnCancel: true,
	}
}

// retry calls fn until it succeeds or ctx is done.
func retry[T any](ctx context.Context, what string, fn func() (T, error)) (T, error) {
	var out T
	err := wait.PollUntilContextCancel(ctx, startRetry, true, func(ctx context.Context) (bool, error) {
		var err error
		out, err = fn()
		if err != nil {
			log.FromContext(ctx).Info("Waiting for "+what, "reason", err.Error())
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return out, fmt.Errorf("waiting for %s: %w", what, err)
	}
	return out, nil
}

// runRuleStatus keeps the conditions of the rules up to date.
func runRuleStatus(ctx context.Context, platform *KCPPlatform) error {
	_ = wait.PollUntilContextCancel(ctx, ruleStatusPeriod, true, func(ctx context.Context) (bool, error) {
		if err := updateRuleStatus(ctx, platform); err != nil {
			log.FromContext(ctx).V(1).Info("Could not update the status of the APIBindingRules", "reason", err.Error())
		}
		return false, nil
	})
	return nil
}

// exportsFound says whether the APIExports the rule names exist. A workspace
// cannot bind one that does not, and no APIBinding is there to say so.
func exportsFound(ctx context.Context, platform Platform, rule *pmcorev1alpha1.APIBindingRule) metav1.Condition {
	cond := metav1.Condition{Type: pmcorev1alpha1.APIBindingRuleExportsFound, Status: metav1.ConditionTrue, Reason: "ExportsFound", ObservedGeneration: rule.Generation}
	var missing, failed []string
	for _, b := range rule.Spec.Bindings {
		name := b.Export.Path + ":" + b.Export.Name
		switch export, err := platform.Export(ctx, b.Export); {
		case err != nil:
			failed = append(failed, fmt.Sprintf("%s: %v", name, err))
		case export == nil:
			missing = append(missing, name)
		}
	}
	switch {
	case len(missing) > 0:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "ExportsNotFound", "APIExports that do not exist: "+strings.Join(missing, ", ")
	case len(failed) > 0:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionUnknown, "ExportsNotRead", strings.Join(failed, "; ")
	}
	return cond
}

func updateRuleStatus(ctx context.Context, platform *KCPPlatform) error {
	cl, err := platform.SystemClient()
	if err != nil {
		return err
	}
	rules := &pmcorev1alpha1.APIBindingRuleList{}
	if err := cl.List(ctx, rules); err != nil {
		return err
	}
	var errs []error
	for i := range rules.Items {
		rule := &rules.Items[i]
		cond := metav1.Condition{Type: pmcorev1alpha1.APIBindingRuleValid, Status: metav1.ConditionTrue, Reason: "Valid", ObservedGeneration: rule.Generation}
		if err := Validate(rule); err != nil {
			cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "Invalid", err.Error()
		}
		updated := rule.DeepCopy()
		meta.SetStatusCondition(&updated.Status.Conditions, cond)
		meta.SetStatusCondition(&updated.Status.Conditions, exportsFound(ctx, platform, rule))
		if equality.Semantic.DeepEqual(rule.Status, updated.Status) {
			continue
		}
		if err := cl.Status().Patch(ctx, updated, ctrlruntimeclient.MergeFrom(rule)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
