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
	"go.platform-mesh.io/golang-commons/controller/lifecycle/ratelimiter"
	iclient "go.platform-mesh.io/pm-keycloak-operator/internal/client"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"
	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/lifecycle"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

const (
	accountCleanupReconcilerName = "AccountCleanupReconciler"
	// AccountCleanupFinalizer holds an organization's Account until its
	// realm and authentication configuration are gone.
	AccountCleanupFinalizer = "keycloak.platform-mesh.io/account-cleanup"
)

// AccountCleanupController holds the Accounts of organizations with a
// finalizer and, when one is deleted, runs the terminate steps of the
// organization subroutines. Workspaces of the flat WorkspaceTypes carry no
// terminator; the Account in root:orgs stays reachable while the workspace
// goes.
type AccountCleanupController struct {
	engageOpts  mcbuilder.EngageOptions
	lifecycle   *lifecycle.Lifecycle
	rateLimiter workqueue.TypedRateLimiter[mcreconcile.Request]
}

func NewAccountCleanupController(kcpClientGetter iclient.KCPClientGetter, cfg config.Config, inClusterClient ctrlruntimeclient.Client, mgr mcmanager.Manager) (*AccountCleanupController, error) {
	rl, err := ratelimiter.NewStaticThenExponentialRateLimiter[mcreconcile.Request](ratelimiter.NewConfig())
	if err != nil {
		return nil, fmt.Errorf("creating RateLimiter: %w", err)
	}
	subs, err := orgSubroutines(cfg, mgr, kcpClientGetter, inClusterClient)
	if err != nil {
		return nil, err
	}
	// In reverse: undo what was set up last first.
	var terminators []subroutines.Terminator
	for i := len(subs) - 1; i >= 0; i-- {
		if t, ok := subs[i].(subroutines.Terminator); ok {
			terminators = append(terminators, t)
		}
	}
	lc := lifecycle.New(mgr, accountCleanupReconcilerName, func() ctrlruntimeclient.Object {
		return &pmcorev1alpha1.Account{}
	}, &accountCleanup{terminators: terminators})
	return &AccountCleanupController{lifecycle: lc, rateLimiter: rl}, nil
}

// WithEngageOptions limits which clusters the controller engages with.
func (r *AccountCleanupController) WithEngageOptions(opts mcbuilder.EngageOptions) *AccountCleanupController {
	r.engageOpts = opts
	return r
}

func (r *AccountCleanupController) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	return r.lifecycle.Reconcile(ctx, req)
}

func (r *AccountCleanupController) SetupWithManager(mgr mcmanager.Manager, cfg *platformeshconfig.CommonServiceConfig) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named(accountCleanupReconcilerName).
		For(&pmcorev1alpha1.Account{}, r.engageOpts).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{
			MaxConcurrentReconciles: cfg.MaxConcurrentReconciles,
			RateLimiter:             r.rateLimiter,
		}).
		Complete(r)
}

// accountCleanup runs the terminate steps of the organization subroutines on
// the LogicalCluster of the organization's workspace, as far as they read
// it: its path.
type accountCleanup struct {
	terminators []subroutines.Terminator
}

var (
	_ subroutines.Processor = (*accountCleanup)(nil)
	_ subroutines.Finalizer = (*accountCleanup)(nil)
)

func (a *accountCleanup) GetName() string { return "AccountCleanupSubroutine" }

// Process does nothing: the organization's workspace is set up by the
// LogicalCluster controller.
func (a *accountCleanup) Process(context.Context, ctrlruntimeclient.Object) (subroutines.Result, error) {
	return subroutines.OK(), nil
}

func (a *accountCleanup) Finalizers(obj ctrlruntimeclient.Object) []string {
	if obj.(*pmcorev1alpha1.Account).Spec.Type != pmcorev1alpha1.AccountTypeOrg {
		return nil
	}
	return []string{AccountCleanupFinalizer}
}

func (a *accountCleanup) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	if account.Spec.Type != pmcorev1alpha1.AccountTypeOrg {
		return subroutines.OK(), nil
	}
	lc := &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        kcpcorev1alpha1.LogicalClusterName,
			Annotations: map[string]string{kcpcore.LogicalClusterPathAnnotationKey: config.OrgsClusterPath + ":" + account.Name},
		},
	}
	for _, t := range a.terminators {
		result, err := t.Terminate(ctx, lc)
		if err != nil || !result.IsContinue() {
			return result, err
		}
	}
	return subroutines.OK(), nil
}
