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
	"strings"
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

// Controller coalesces authorization events by logical workspace.
type Controller struct {
	Reconciler *Reconciler
	Accounts   Lister
	Bindings   Lister
}

func fromExport(prefix string) mcbuilder.ClusterFilterFunc {
	return func(name multicluster.ClusterName, _ cluster.Cluster) bool {
		return strings.HasPrefix(string(name), prefix+"/")
	}
}

func workspaceRequest(name string) mcreconcile.Request {
	return mcreconcile.Request{ClusterName: multicluster.ClusterName(name)}
}

func workspaceEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, workspace, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(context.Context, ctrlruntimeclient.Object) []mcreconcile.Request {
		return []mcreconcile.Request{workspaceRequest(workspace)}
	})
}

func (c *Controller) bindingEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, workspace, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, obj ctrlruntimeclient.Object) []mcreconcile.Request {
		binding := obj.(*rbacv1.ClusterRoleBinding)
		if binding.Labels[pmauthorization.ManagedLabel] != "true" {
			return nil
		}
		requests := []mcreconcile.Request{workspaceRequest(workspace)}
		if role, _ := pmauthorization.RoleOf(binding); role == owner && c.Reconciler.Backend == pmauthorization.BackendKube {
			descendants, err := descendantClusters(ctx, c.Accounts, workspace)
			if err != nil {
				ctrl.LoggerFrom(ctx).Error(err, "Listing descendants", "workspace", workspace)
			}
			for _, name := range descendants {
				requests = append(requests, workspaceRequest(name))
			}
		}
		return requests
	})
}

func (c *Controller) permissionsEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, provider, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, _ ctrlruntimeclient.Object) []mcreconcile.Request {
		requests, err := consumerRequests(ctx, c.Bindings, provider)
		if err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "Listing consumer workspaces", "provider", provider)
		}
		return requests
	})
}

func consumerRequests(ctx context.Context, lister Lister, provider string) ([]mcreconcile.Request, error) {
	var bindings kcpapisv1alpha2.APIBindingList
	if err := lister.List(ctx, &bindings); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var requests []mcreconcile.Request
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		name := logicalcluster.From(binding).String()
		if binding.Status.APIExportClusterName == provider && name != "" && !seen[name] {
			seen[name] = true
			requests = append(requests, workspaceRequest(name))
		}
	}
	return requests, nil
}

func (c *Controller) SetupWithManager(mgr mcmanager.Manager) error {
	core := mcbuilder.WithClusterFilter(fromExport("core"))
	builder := mcbuilder.ControllerManagedBy(mgr).Named("account-authorization").
		Watches(&rbacv1.ClusterRoleBinding{}, c.bindingEvent, mcbuilder.WithClusterFilter(fromExport("assignments"))).
		Watches(&pmcorev1alpha1.AccountInfo{}, workspaceEvent, core)
	if c.Bindings != nil {
		builder.Watches(&kcpapisv1alpha2.APIBinding{}, workspaceEvent, core).
			Watches(&pmprovidersv1alpha1.ProviderPermissions{}, c.permissionsEvent, mcbuilder.WithClusterFilter(fromExport("providers")), mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{}))
	}
	return builder.Complete(c)
}

func (c *Controller) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	err := c.Reconciler.ReconcileWorkspace(ctx, string(req.ClusterName))
	if errors.Is(err, ErrStorePending) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{}, err
}
