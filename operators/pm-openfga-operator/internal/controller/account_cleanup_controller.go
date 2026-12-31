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

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	platformeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/controller/lifecycle/ratelimiter"
	iclient "go.platform-mesh.io/pm-openfga-operator/internal/client"
	"go.platform-mesh.io/pm-openfga-operator/internal/fga"
	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"
	"go.platform-mesh.io/subroutines/lifecycle"

	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const accountCleanupReconcilerName = "AccountCleanupReconciler"

// AccountCleanupController holds every Account with a finalizer and cleans
// up what OpenFGA keeps for it when it is deleted (see
// subroutine.AccountCleanupSubroutine).
type AccountCleanupController struct {
	engageOpts  mcbuilder.EngageOptions
	lifecycle   *lifecycle.Lifecycle
	rateLimiter workqueue.TypedRateLimiter[mcreconcile.Request]
}

func NewAccountCleanupController(cfg config.Config, mgr mcmanager.Manager, fgaClient openfgav1.OpenFGAServiceClient, storeIDGetter fga.StoreIDGetter, kcpClientGetter iclient.KCPClientGetter) (*AccountCleanupController, error) {
	rl, err := ratelimiter.NewStaticThenExponentialRateLimiter[mcreconcile.Request](ratelimiter.NewConfig())
	if err != nil {
		return nil, fmt.Errorf("creating RateLimiter: %w", err)
	}
	org, err := subroutine.NewWorkspaceInitializer(cfg, mgr, kcpClientGetter, cfg.FGA.CreatorRelation, cfg.FGA.ObjectType, kcpClientGetter)
	if err != nil {
		return nil, fmt.Errorf("creating WorkspaceInitializer: %w", err)
	}
	other := subroutine.NewAccountTuplesSubroutine(mgr, fgaClient, storeIDGetter, cfg.FGA.CreatorRelation, cfg.FGA.ParentRelation, cfg.FGA.ObjectType, kcpClientGetter)
	lc := lifecycle.New(mgr, accountCleanupReconcilerName, func() ctrlruntimeclient.Object {
		return &pmcorev1alpha1.Account{}
	}, subroutine.NewAccountCleanupSubroutine(mgr, org, other))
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
