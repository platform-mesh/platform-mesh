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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/accountworkspace"
	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/controller/filter"
	"go.platform-mesh.io/golang-commons/logger"
	iclient "go.platform-mesh.io/pm-keycloak-operator/internal/client"
	"go.platform-mesh.io/pm-keycloak-operator/internal/subroutine"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"
	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/component"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
)

const (
	// OrgFinalizer holds the deletion of an organization's Account until
	// its realm, identity provider and authentication configuration are gone.
	OrgFinalizer = "keycloak.platform-mesh.io/org"
	// IdentityReadyCondition is True on an organization's Account once its
	// realm, identity provider, invites and authentication configuration are
	// set up: its members can log in.
	IdentityReadyCondition = "IdentityReady"
)

// SetupOrgIdentity sets up the reconciler that does for organization
// Accounts what the keycloak workspace initializer and terminator did for
// their workspaces.
//
// kcpClientGetter must reach workspaces by their logical cluster (the
// config-based getter); the subroutines run in the context of the
// organization's workspace as the core provider engages it.
func SetupOrgIdentity(mgr mcmanager.Manager, cfg config.Config, commonCfg *platformeshconfig.CommonServiceConfig, inClusterClient ctrlruntimeclient.Client, kcpClientGetter iclient.KCPClientGetter, log *logger.Logger) error {
	if cfg.IDP.AdditionalRedirectURLs == nil {
		cfg.IDP.AdditionalRedirectURLs = []string{}
	}
	subs, err := orgSubroutines(cfg, mgr, providerStrippingGetter{kcpClientGetter}, inClusterClient)
	if err != nil {
		return err
	}
	rec := component.New(mgr, component.Options{
		Finalizer:     OrgFinalizer,
		ConditionType: IdentityReadyCondition,
		NewObject:     func() component.Object { return &pmcorev1alpha1.Account{} },
		Applies: func(obj component.Object) bool {
			return obj.(*pmcorev1alpha1.Account).Spec.Type == pmcorev1alpha1.AccountTypeOrg
		},
		Target:      orgTarget,
		Subroutines: subs,
		PrepareContext: func(ctx context.Context) context.Context {
			return logger.SetLoggerInContext(ctx, log.ChildLogger("controller", "OrgIdentity"))
		},
	})
	if err := mcbuilder.ControllerManagedBy(mgr).
		Named("OrgIdentity").
		For(&pmcorev1alpha1.Account{}, WithClustersFromNamedProvider(config.CoreProviderName, config.ProviderSeparator)).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: commonCfg.MaxConcurrentReconciles}).
		WithEventFilter(filter.DebugResourcesBehaviourPredicate(commonCfg.DebugLabelValue)).
		Complete(rec); err != nil {
		return fmt.Errorf("setting up OrgIdentity controller: %w", err)
	}
	return nil
}

// orgTarget runs the subroutines on a stand-in for the LogicalCluster of the
// organization's workspace, in the context of that workspace as the core
// provider engages it.
func orgTarget(ctx context.Context, cl ctrlruntimeclient.Client, cluster multicluster.ClusterName, obj component.Object) (component.Target, error) {
	_, parent, _ := strings.Cut(string(cluster), config.ProviderSeparator)
	ws, err := accountworkspace.Get(ctx, cl, logicalcluster.Name(parent), obj.GetName())
	if err != nil {
		return component.Target{}, err
	}
	t := component.Target{Object: ws.LogicalCluster, Ready: ws.Ready && !ws.Cluster.Empty(), Reason: "the organization's workspace is not Ready yet"}
	if !ws.Cluster.Empty() {
		t.Cluster = config.MultiProviderName(config.CoreProviderName, ws.Cluster.String())
	}
	return t, nil
}

// providerStrippingGetter reaches the workspace of the context by its logical
// cluster: the context names it as the manager engages it, with the
// provider's name in front.
type providerStrippingGetter struct {
	iclient.KCPClientGetter
}

func (g providerStrippingGetter) NewClientFromContext(ctx context.Context) (ctrlruntimeclient.Client, error) {
	name, ok := mccontext.ClusterFrom(ctx)
	if !ok {
		return nil, fmt.Errorf("no cluster set in context")
	}
	if _, cluster, found := strings.Cut(string(name), config.ProviderSeparator); found {
		name = multicluster.ClusterName(cluster)
	}
	return g.NewClientForLogicalCluster(ctx, string(name))
}

// orgSubroutines builds the organization subroutine chain from the initializer toggles.
func orgSubroutines(cfg config.Config, mgr mcmanager.Manager, kcpClientGetter iclient.KCPClientGetter, inClusterClient ctrlruntimeclient.Client) ([]subroutines.Subroutine, error) {
	var subs []subroutines.Subroutine

	if cfg.Initializer.IDPEnabled {
		idpSub, err := subroutine.NewIDPSubroutine(inClusterClient, mgr, kcpClientGetter, cfg)
		if err != nil {
			return nil, fmt.Errorf("creating IDP subroutine: %w", err)
		}
		subs = append(subs, idpSub)
	}
	if cfg.Initializer.InviteEnabled {
		inviteSub, err := subroutine.NewInviteSubroutine(mgr, kcpClientGetter)
		if err != nil {
			return nil, fmt.Errorf("creating Invite subroutine: %w", err)
		}
		subs = append(subs, inviteSub)
	}
	if cfg.Initializer.WorkspaceAuthEnabled {
		subs = append(subs, subroutine.NewWorkspaceAuthConfigurationSubroutine(inClusterClient, mgr, kcpClientGetter, cfg))
	}
	return subs, nil
}
