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

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	mcpcache "github.com/kcp-dev/multicluster-provider/pkg/cache"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

// RoleAssignmentController watches RoleAssignments in every workspace that binds the
// authorization.platform-mesh.io APIExport.
type RoleAssignmentController struct {
	Manager    mcmanager.Manager
	Reconciler *Reconciler
	// Bindings lists APIBindings through the core export across shards in RBAC
	// mode, where workspace inputs (APIBindings, AccountInfo, ProviderPermissions)
	// are watched too.
	Bindings mcpcache.Lister
}

func fromExport(prefix string) mcbuilder.ClusterFilterFunc {
	return func(name multicluster.ClusterName, _ cluster.Cluster) bool {
		return strings.HasPrefix(string(name), prefix+"/")
	}
}

// Workspace input changes coalesce on one queue key, independent of the
// changed object's name. Deleted bindings and permissions take the same path.
func workspaceEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	return handler.TypedEnqueueRequestsFromMapFunc(func(context.Context, ctrlruntimeclient.Object) []mcreconcile.Request {
		return []mcreconcile.Request{{ClusterName: name}}
	})
}

func (controller *RoleAssignmentController) SetupWithManager(mgr mcmanager.Manager) error {
	builder := mcbuilder.ControllerManagedBy(mgr).Named("role-assignment").
		For(&pmauthorizationv1alpha1.RoleAssignment{}, mcbuilder.WithClusterFilter(fromExport("assignments")))
	if controller.Bindings != nil {
		core := mcbuilder.WithClusterFilter(fromExport("core"))
		builder.Watches(&kcpapisv1alpha2.APIBinding{}, workspaceEvent, core).
			Watches(&pmcorev1alpha1.AccountInfo{}, workspaceEvent, core).
			Watches(&pmprovidersv1alpha1.ProviderPermissions{}, workspaceEvent, mcbuilder.WithClusterFilter(fromExport("providers")), mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{}))
	}
	return builder.Complete(controller)
}

// Refresh assignments and inherited-only access, including workspaces without a local assignment.
func (controller *RoleAssignmentController) refresh(ctx context.Context, name string) error {
	core, err := controller.Reconciler.Workspaces.Core(name)
	if err != nil {
		return err
	}
	var info pmcorev1alpha1.AccountInfo
	if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	// Every account workspace binds the authorization export. Until the
	// provider has engaged it, this fails and the request is retried.
	c, err := controller.Reconciler.Workspaces.Authorization(name)
	if err != nil {
		return err
	}
	if err := controller.Reconciler.syncInherited(ctx, name); err != nil {
		return err
	}
	var assignments pmauthorizationv1alpha1.RoleAssignmentList
	if err := c.List(ctx, &assignments); err != nil {
		return err
	}
	var errs []error
	for i := range assignments.Items {
		err := controller.Reconciler.Reconcile(ctx, c, name, &assignments.Items[i])
		if err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, ErrPermissionNotExpressible) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (controller *RoleAssignmentController) refreshConsumers(ctx context.Context, provider string) error {
	var bindings kcpapisv1alpha2.APIBindingList
	if err := controller.Bindings.List(ctx, &bindings); err != nil {
		return err
	}
	seen := map[string]bool{}
	var errs []error
	for _, binding := range bindings.Items {
		name := logicalcluster.From(&binding).String()
		if binding.Status.APIExportClusterName == provider && !seen[name] {
			seen[name] = true
			errs = append(errs, controller.refresh(ctx, name))
		}
	}
	return errors.Join(errs...)
}

// Reconcile resolves the assignment's workspace and projects it.
func (controller *RoleAssignmentController) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	export, name, _ := strings.Cut(string(req.ClusterName), "/")
	switch export {
	case "core":
		return ctrl.Result{}, controller.refresh(ctx, name)
	case "providers":
		return ctrl.Result{}, controller.refreshConsumers(ctx, name)
	}
	cluster, err := controller.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cluster.GetClient()
	var assignment pmauthorizationv1alpha1.RoleAssignment
	if err := c.Get(ctx, req.NamespacedName, &assignment); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	err = controller.Reconciler.Reconcile(ctx, c, name, &assignment)
	if errors.Is(err, ErrPermissionNotExpressible) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, err
}
