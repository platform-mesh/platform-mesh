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
	"fmt"
	"strings"
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// AccountReconciler synchronizes account authorization from workspace bindings.
type AccountReconciler struct {
	Workspaces Workspaces
	Backend    pmauthorization.Backend
	FGA        FGA
	// Accounts lists AccountInfos to find an account's descendants.
	Accounts Lister
	// Bindings lists APIBindings of consumers for provider permission changes.
	Bindings Lister
	enqueue  func(mcreconcile.Request)
}

// reconcileWorkspace reads the current assignments from one account workspace.
func (r *AccountReconciler) reconcileWorkspace(ctx context.Context, cluster string) error {
	core, err := r.Workspaces.Core(cluster)
	if errors.Is(err, multicluster.ErrClusterNotFound) {
		// AccountInfo events also enqueue newly engaged workspaces.
		return nil
	}
	if err != nil {
		return err
	}
	var info pmcorev1alpha1.AccountInfo
	if err := core.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		if apierrors.IsForbidden(err) && r.Accounts != nil {
			// A workspace loses virtual workspace access as its APIBinding is
			// deleted. Check whether an active AccountInfo still backs the request.
			var infos pmcorev1alpha1.AccountInfoList
			if listErr := r.Accounts.List(ctx, &infos); listErr != nil {
				return errors.Join(err, listErr)
			}
			for _, account := range infos.Items {
				if account.Spec.Account.GeneratedClusterId == cluster && account.DeletionTimestamp.IsZero() {
					return err
				}
			}
			return nil
		}
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	if !info.DeletionTimestamp.IsZero() {
		return nil
	}
	// The parent Account starts terminating before the workspace loses its
	// APIBindings. Skip RBAC writes as soon as the owner of the workspace is gone.
	var parentAccount *pmcorev1alpha1.Account
	if r.Backend == pmauthorization.BackendKube && info.Spec.ParentAccount != nil {
		parentCore, err := r.Workspaces.Core(info.Spec.Account.OriginClusterId)
		if err != nil {
			return err
		}
		parentAccount = &pmcorev1alpha1.Account{}
		if err := parentCore.Get(ctx, ctrlruntimeclient.ObjectKey{Name: info.Spec.Account.Name}, parentAccount); err != nil {
			return ctrlruntimeclient.IgnoreNotFound(err)
		}
		if !parentAccount.DeletionTimestamp.IsZero() {
			return nil
		}
	}
	target, err := r.Workspaces.Authorization(cluster)
	if err != nil {
		return err
	}
	assignments, err := listAssignments(ctx, target)
	if err != nil {
		return err
	}

	var namespaceBindings rbacv1.RoleBindingList
	if err := target.List(ctx, &namespaceBindings, ctrlruntimeclient.MatchingLabels{pmauthorization.ManagedLabel: "true"}); err != nil {
		return err
	}

	switch r.Backend {
	case pmauthorization.BackendKube:
		return r.syncRBAC(ctx, target, cluster, &info, parentAccount, assignments, namespaceBindings.Items)
	case pmauthorization.BackendOpenFGA:
		return errors.Join(
			r.FGA.Sync(ctx, &info, assignments, namespaceBindings.Items),
			(&rbac{client: target}).syncNamespaceWorkspaceAccess(ctx, namespaceBindings.Items, true),
		)
	default:
		return fmt.Errorf("invalid backend %q", r.Backend)
	}
}

func listAssignments(ctx context.Context, c ctrlruntimeclient.Client) ([]rbacv1.ClusterRoleBinding, error) {
	var bindings rbacv1.ClusterRoleBindingList
	if err := c.List(ctx, &bindings, ctrlruntimeclient.MatchingLabels{pmauthorization.ManagedLabel: "true"}); err != nil {
		return nil, err
	}
	return bindings.Items, nil
}

func (r *AccountReconciler) syncRBAC(ctx context.Context, target ctrlruntimeclient.Client, cluster string, info *pmcorev1alpha1.AccountInfo, account *pmcorev1alpha1.Account, assignments []rbacv1.ClusterRoleBinding, namespaceBindings []rbacv1.RoleBinding) error {
	backend := &rbac{client: target}
	bindingErr := errors.Join(
		r.syncInherited(ctx, target, info),
		r.syncParentAccount(ctx, info, account, assignments),
		backend.syncNamespaceWorkspaceAccess(ctx, namespaceBindings, false),
	)
	catalog, err := buildCatalog(ctx, r.Workspaces, cluster)
	if err != nil {
		return errors.Join(bindingErr, err)
	}
	return errors.Join(bindingErr, backend.ensureRoles(ctx, catalog), backend.ensureNamespaceRoles(ctx, catalog.NamespaceRules))
}

func (r *AccountReconciler) syncParentAccount(ctx context.Context, info *pmcorev1alpha1.AccountInfo, account *pmcorev1alpha1.Account, assignments []rbacv1.ClusterRoleBinding) error {
	// Organization Accounts are authorized against the orgs store.
	if account == nil {
		return nil
	}
	parentClient, err := r.Workspaces.Authorization(info.Spec.Account.OriginClusterId)
	if err != nil {
		return err
	}
	return (&rbac{client: parentClient}).applyAccount(ctx, account, assignments)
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

func (r *AccountReconciler) accountInfoEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, workspace, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, obj ctrlruntimeclient.Object) []mcreconcile.Request {
		requests := []mcreconcile.Request{workspaceRequest(workspace)}
		info := obj.(*pmcorev1alpha1.AccountInfo)
		if store := info.Spec.FGA.Store.Id; r.Backend == pmauthorization.BackendOpenFGA && store != "" {
			requests = append(requests, workspaceRequest(namespaceSweepRequestPrefix+store))
		}
		return requests
	})
}

func (r *AccountReconciler) reconcileNamespaceStore(ctx context.Context, store string) (ctrl.Result, error) {
	backend, ok := r.FGA.(*openFGA)
	if !ok {
		return ctrl.Result{}, nil
	}
	var infos pmcorev1alpha1.AccountInfoList
	if err := r.Accounts.List(ctx, &infos); err != nil {
		return ctrl.Result{}, err
	}
	workspaces := make(map[string]bool)
	for _, info := range infos.Items {
		if info.Spec.FGA.Store.Id == store && info.DeletionTimestamp.IsZero() && info.Spec.Account.GeneratedClusterId != "" {
			workspaces[info.Spec.Account.GeneratedClusterId] = true
		}
	}
	clusters, next, err := backend.sweepNamespaces(ctx, store, workspaces)
	if err != nil {
		return ctrl.Result{}, err
	}
	for _, name := range clusters {
		r.enqueue(workspaceRequest(name))
	}
	return ctrl.Result{RequeueAfter: next}, nil
}

func (r *AccountReconciler) bindingEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, workspace, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, obj ctrlruntimeclient.Object) []mcreconcile.Request {
		binding := obj.(*rbacv1.ClusterRoleBinding)
		if binding.Labels[pmauthorization.ManagedLabel] != "true" {
			return nil
		}
		if r.Backend == pmauthorization.BackendKube {
			if req, ok := accountOwnerRequest(workspace, binding); ok {
				return []mcreconcile.Request{req}
			}
		}
		requests := []mcreconcile.Request{workspaceRequest(workspace)}
		if role, _ := pmauthorization.RoleOf(binding); role == owner && r.Backend == pmauthorization.BackendKube {
			requests = append(requests, workspaceRequest(descendantsRequestPrefix+workspace))
		}
		return requests
	})
}

const (
	parentAccountRequestPrefix  = "parent-account/"
	descendantsRequestPrefix    = "descendants/"
	namespaceSweepRequestPrefix = "namespace-store/"
)

// accountOwnerRequest records the reference from the event so lookup failures
// can be retried by Reconcile, including after the RBAC object has been deleted.
func accountOwnerRequest(parent string, obj ctrlruntimeclient.Object) (mcreconcile.Request, bool) {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.APIVersion != pmcorev1alpha1.SchemeGroupVersion.String() || ref.Kind != "Account" || ref.UID == "" {
			continue
		}
		name := "platform-mesh:account:" + ref.Name + ":"
		if obj.GetName() != name+owner && obj.GetName() != name+member {
			continue
		}
		return mcreconcile.Request{
			ClusterName: multicluster.ClusterName(parentAccountRequestPrefix + parent),
			Request:     ctrl.Request{NamespacedName: ctrlruntimeclient.ObjectKey{Namespace: string(ref.UID), Name: ref.Name}},
		}, true
	}
	return mcreconcile.Request{}, false
}

func accountRoleEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, workspace, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, obj ctrlruntimeclient.Object) []mcreconcile.Request {
		if obj.GetLabels()[pmauthorization.ManagedLabel] != "true" {
			return nil
		}
		if req, ok := accountOwnerRequest(workspace, obj); ok {
			return []mcreconcile.Request{req}
		}
		if obj.GetName() == pmauthorization.RoleName(owner) || obj.GetName() == pmauthorization.RoleName(member) {
			return []mcreconcile.Request{workspaceRequest(workspace)}
		}
		if obj.GetName() == pmauthorization.NamespaceRoleName(owner) || obj.GetName() == pmauthorization.NamespaceRoleName(member) || obj.GetName() == namespaceAccessRole {
			return []mcreconcile.Request{workspaceRequest(workspace)}
		}
		return nil
	})
}

func (r *AccountReconciler) reconcileAccountOwner(ctx context.Context, parent string, uid types.UID, name string) error {
	core, err := r.Workspaces.Core(parent)
	if err != nil {
		return err
	}
	key := ctrlruntimeclient.ObjectKey{Name: name}
	var account pmcorev1alpha1.Account
	if err := core.Get(ctx, key, &account); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	if account.UID != uid || !account.DeletionTimestamp.IsZero() {
		return nil
	}
	var child kcptenancyv1alpha1.Workspace
	if err := core.Get(ctx, key, &child); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	if child.Spec.Cluster == "" || !child.DeletionTimestamp.IsZero() {
		return nil
	}
	return r.reconcileWorkspace(ctx, child.Spec.Cluster)
}

func (r *AccountReconciler) permissionsEvent(name multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	_, provider, _ := strings.Cut(string(name), "/")
	return handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, _ ctrlruntimeclient.Object) []mcreconcile.Request {
		requests, err := consumerRequests(ctx, r.Bindings, provider)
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

func (r *AccountReconciler) SetupWithManager(mgr mcmanager.Manager, started func()) error {
	core := mcbuilder.WithClusterFilter(fromExport("core"))
	builder := mcbuilder.ControllerManagedBy(mgr).Named("account-authorization").
		WatchesRawSource(source.TypedFunc[mcreconcile.Request](func(_ context.Context, queue workqueue.TypedRateLimitingInterface[mcreconcile.Request]) error {
			r.enqueue = queue.Add
			started()
			return nil
		})).
		Watches(&rbacv1.ClusterRoleBinding{}, r.bindingEvent, mcbuilder.WithClusterFilter(fromExport("assignments"))).
		Watches(&pmcorev1alpha1.AccountInfo{}, r.accountInfoEvent, core)
	builder.Watches(&rbacv1.RoleBinding{}, workspaceEvent, mcbuilder.WithClusterFilter(fromExport("assignments")))
	builder.Watches(&rbacv1.ClusterRole{}, accountRoleEvent, mcbuilder.WithClusterFilter(fromExport("assignments")))
	if r.Bindings != nil {
		builder.Watches(&kcpapisv1alpha2.APIBinding{}, workspaceEvent, core).
			Watches(&pmprovidersv1alpha1.ProviderPermissions{}, r.permissionsEvent, mcbuilder.WithClusterFilter(fromExport("providers")), mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{}))
	}
	return builder.Complete(r)
}

func (r *AccountReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	workspace := string(req.ClusterName)
	if parent, ok := strings.CutPrefix(workspace, parentAccountRequestPrefix); ok {
		return ctrl.Result{}, r.reconcileAccountOwner(ctx, parent, types.UID(req.Namespace), req.Name)
	}
	if store, ok := strings.CutPrefix(workspace, namespaceSweepRequestPrefix); ok {
		return r.reconcileNamespaceStore(ctx, store)
	}
	if ancestor, ok := strings.CutPrefix(workspace, descendantsRequestPrefix); ok {
		descendants, err := descendantClusters(ctx, r.Accounts, ancestor)
		if err != nil {
			return ctrl.Result{}, err
		}
		for _, child := range descendants {
			r.enqueue(workspaceRequest(child))
		}
		return ctrl.Result{}, nil
	}
	err := r.reconcileWorkspace(ctx, workspace)
	if errors.Is(err, errStorePending) {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{}, err
}
