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

package authz

import (
	"context"
	"errors"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

// GrantController watches AuthorizationGrants in every workspace that binds the
// core.platform-mesh.io APIExport.
type GrantController struct {
	Manager    mcmanager.Manager
	Reconciler *Reconciler
}

// SetupWithManager registers the grant controller.
func (g *GrantController) SetupWithManager(mgr mcmanager.Manager) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named("authorization-grant").
		For(&pmcorev1alpha1.AuthorizationGrant{}).
		Complete(g)
}

// Reconcile resolves the grant's workspace and projects it.
func (g *GrantController) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cluster, err := g.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cluster.GetClient()
	var grant pmcorev1alpha1.AuthorizationGrant
	if err := c.Get(ctx, req.NamespacedName, &grant); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	err = g.Reconciler.Reconcile(ctx, c, string(req.ClusterName), &grant)
	if errors.Is(err, ErrUnsupportedCapability) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, err
}
