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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/controller/filter"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/pm-authentication-operator/internal/authconfig"
	iclient "go.platform-mesh.io/pm-authentication-operator/internal/client"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

// AccountInfoName is the name of the AccountInfo of a workspace.
const AccountInfoName = "account"

// AccountInfoReconciler keeps the authentication configuration of every
// organization in step with the OIDC information published in the
// organization's AccountInfo.
//
// That covers what the initializer does not: organizations that existed
// before this operator did, and an identity provider that changes what it
// publishes, such as a new issuer.
//
// The AccountInfo is only read. The configuration is removed by the
// terminator when the organization workspace is deleted.
type AccountInfoReconciler struct {
	log             *logger.Logger
	mgr             mcmanager.Manager
	kcpClientGetter iclient.KCPClientGetter
	cfg             config.Config
}

func NewAccountInfoReconciler(log *logger.Logger, mgr mcmanager.Manager, kcpClientGetter iclient.KCPClientGetter, cfg config.Config) *AccountInfoReconciler {
	return &AccountInfoReconciler{log: log, mgr: mgr, kcpClientGetter: kcpClientGetter, cfg: cfg}
}

func (r *AccountInfoReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	if req.Name != AccountInfoName {
		return ctrl.Result{}, nil
	}

	cluster, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}

	var accountInfo pmcorev1alpha1.AccountInfo
	if err := cluster.GetClient().Get(ctx, req.NamespacedName, &accountInfo); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("getting AccountInfo: %w", err)
	}

	org, ok := organizationOf(&accountInfo)
	if !ok {
		return ctrl.Result{}, nil
	}
	// Nothing to configure yet; the identity provider's update of the
	// AccountInfo triggers the next reconcile.
	if !authconfig.Ready(accountInfo.Spec.OIDC) {
		r.log.Debug().Str("organization", org).Msg("AccountInfo has no OIDC issuer or clients yet")
		return ctrl.Result{}, nil
	}

	orgsClient, err := r.kcpClientGetter.NewClientForLogicalCluster(ctx, config.OrgsClusterPath)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting orgs client: %w", err)
	}
	if err := authconfig.Ensure(ctx, orgsClient, r.cfg, org, accountInfo.Spec.OIDC); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// organizationOf returns the name of the organization whose own workspace
// accountInfo belongs to. It reports false for the AccountInfo of an account
// below an organization and for one that is being deleted.
func organizationOf(accountInfo *pmcorev1alpha1.AccountInfo) (string, bool) {
	if accountInfo.DeletionTimestamp != nil {
		return "", false
	}
	spec := accountInfo.Spec
	if spec.ParentAccount != nil || spec.Account.Type != pmcorev1alpha1.AccountTypeOrg || spec.Account.Name == "" {
		return "", false
	}
	return spec.Account.Name, true
}

func (r *AccountInfoReconciler) SetupWithManager(mgr mcmanager.Manager, cfg *platformeshconfig.CommonServiceConfig) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named("AccountInfoAuthentication").
		For(&pmcorev1alpha1.AccountInfo{}).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: cfg.MaxConcurrentReconciles}).
		WithEventFilter(filter.DebugResourcesBehaviourPredicate(cfg.DebugLabelValue)).
		Complete(r)
}
