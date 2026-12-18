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

package controller

import (
	"context"
	"fmt"
	"strings"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/accountworkspace"
	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/controller/filter"
	"go.platform-mesh.io/golang-commons/logger"
	iclient "go.platform-mesh.io/pm-openfga-operator/internal/client"
	"go.platform-mesh.io/pm-openfga-operator/internal/fga"
	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"
	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/component"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

const (
	// AccountFinalizer holds the deletion of an Account until its Store (an
	// organization) or its tuples (any other Account) are gone.
	AccountFinalizer = "openfga.platform-mesh.io/account"
	// AuthorizationReadyCondition is True on an Account once its Store (an
	// organization) or its tuples (any other Account) are in OpenFGA.
	AuthorizationReadyCondition = "AuthorizationReady"
)

// AccountAuthorizationOptions configure the Account reconcilers.
type AccountAuthorizationOptions struct {
	// CoreProviderName is the name under which the manager engages the
	// clusters bound to core.platform-mesh.io.
	CoreProviderName string
	Log              *logger.Logger
}

// SetupAccountAuthorization sets up the reconcilers that do for Accounts
// what the openfga workspace initializer and terminator did for their
// workspaces: the Store of an organization, the tuples of any other Account.
func SetupAccountAuthorization(mgr mcmanager.Manager, cfg config.Config, commonCfg *platformeshconfig.CommonServiceConfig, fgaClient openfgav1.OpenFGAServiceClient, storeIDGetter fga.StoreIDGetter, kcpClientGetter iclient.KCPClientGetter, opts AccountAuthorizationOptions) error {
	orgSubs, err := orgSubroutines(cfg, mgr, kcpClientGetter, fgaClient, storeIDGetter)
	if err != nil {
		return err
	}
	accountSubs := []subroutines.Subroutine{
		// Terminated last, so a failing tuple cleanup cannot keep the
		// APIBindings, and with them the workspace, from being deleted.
		subroutine.NewAccountTuplesSubroutine(mgr, fgaClient, storeIDGetter, cfg.FGA.CreatorRelation, cfg.FGA.ParentRelation, cfg.FGA.ObjectType, kcpClientGetter),
		bindingFinalizerRelease{subroutine.NewAPIBindingFinalizerReleaseSubroutine(kcpClientGetter)},
	}

	for _, r := range []struct {
		name    string
		applies func(*pmcorev1alpha1.Account) bool
		subs    []subroutines.Subroutine
	}{
		{"OrgAuthorization", func(a *pmcorev1alpha1.Account) bool { return a.Spec.Type == pmcorev1alpha1.AccountTypeOrg }, orgSubs},
		{"AccountAuthorization", func(a *pmcorev1alpha1.Account) bool { return a.Spec.Type != pmcorev1alpha1.AccountTypeOrg }, accountSubs},
	} {
		rec := component.New(mgr, component.Options{
			Finalizer:     AccountFinalizer,
			ConditionType: AuthorizationReadyCondition,
			NewObject:     func() component.Object { return &pmcorev1alpha1.Account{} },
			Applies:       func(obj component.Object) bool { return r.applies(obj.(*pmcorev1alpha1.Account)) },
			Target:        accountTarget(opts.CoreProviderName),
			Subroutines:   r.subs,
			PrepareContext: func(ctx context.Context) context.Context {
				return logger.SetLoggerInContext(ctx, opts.Log.ChildLogger("controller", r.name))
			},
		})
		if err := mcbuilder.ControllerManagedBy(mgr).
			Named(r.name).
			For(&pmcorev1alpha1.Account{}, WithClustersFromNamedProvider(opts.CoreProviderName, config.ProviderSeparator)).
			WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: commonCfg.MaxConcurrentReconciles}).
			WithEventFilter(filter.DebugResourcesBehaviourPredicate(commonCfg.DebugLabelValue)).
			Complete(rec); err != nil {
			return fmt.Errorf("setting up %s controller: %w", r.name, err)
		}
	}
	return nil
}

// accountTarget runs the subroutines on a stand-in for the LogicalCluster of
// the Account's workspace, in the context of that workspace as the core
// provider engages it.
func accountTarget(coreProviderName string) func(ctx context.Context, cl ctrlruntimeclient.Client, cluster multicluster.ClusterName, obj component.Object) (component.Target, error) {
	return func(ctx context.Context, cl ctrlruntimeclient.Client, cluster multicluster.ClusterName, obj component.Object) (component.Target, error) {
		_, parent, _ := strings.Cut(string(cluster), config.ProviderSeparator)
		ws, err := accountworkspace.Get(ctx, cl, logicalcluster.Name(parent), obj.GetName())
		if err != nil {
			return component.Target{}, err
		}
		t := component.Target{Object: ws.LogicalCluster, Ready: ws.Ready && !ws.Cluster.Empty(), Reason: "the Account's workspace is not Ready yet"}
		if !ws.Cluster.Empty() {
			t.Cluster = multicluster.ClusterName(coreProviderName + config.ProviderSeparator + ws.Cluster.String())
		}
		return t, nil
	}
}

// bindingFinalizerRelease releases the APIBinding finalizers of the Account's
// workspace while it is deleted; once the workspace is gone there is nothing
// to release.
type bindingFinalizerRelease struct {
	*subroutine.APIBindingFinalizerReleaseSubroutine
}

func (b bindingFinalizerRelease) Terminate(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	if logicalcluster.From(obj.(*kcpcorev1alpha1.LogicalCluster)).Empty() {
		return subroutines.OK(), nil
	}
	return b.APIBindingFinalizerReleaseSubroutine.Terminate(ctx, obj)
}

// orgSubroutines builds the organization subroutine chain from the initializer toggles.
func orgSubroutines(cfg config.Config, mgr mcmanager.Manager, kcpClientGetter iclient.KCPClientGetter, fgaClient openfgav1.OpenFGAServiceClient, storeIDGetter fga.StoreIDGetter) ([]subroutines.Subroutine, error) {
	var subs []subroutines.Subroutine

	if cfg.Initializer.WorkspaceInitializerEnabled {
		workspaceInitializer, err := subroutine.NewWorkspaceInitializer(cfg, mgr, kcpClientGetter, cfg.FGA.CreatorRelation, cfg.FGA.ObjectType, kcpClientGetter)
		if err != nil {
			return nil, fmt.Errorf("creating workspace initializer: %w", err)
		}
		subs = append(subs, workspaceInitializer)
	}
	if cfg.RekeyOrphanedTuplesEnabled {
		subs = append(subs, subroutine.NewRekeyTuplesSubroutine(cfg, mgr, fgaClient, storeIDGetter, kcpClientGetter))
	}
	return subs, nil
}
