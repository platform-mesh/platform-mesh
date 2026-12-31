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

package workspace

import (
	"context"
	"fmt"

	"go.platform-mesh.io/account-operator/pkg/clusteredname"
	"go.platform-mesh.io/account-operator/pkg/subroutines/manageaccountinfo"
	"go.platform-mesh.io/account-operator/pkg/subroutines/util"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/apis/static-assets/accountkinds"
	"go.platform-mesh.io/golang-commons/controller/lifecycle/ratelimiter"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
	conditionsapi "github.com/kcp-dev/sdk/apis/third_party/conditions/apis/conditions/v1alpha1"
	conditionshelper "github.com/kcp-dev/sdk/apis/third_party/conditions/util/conditions"
)

var _ subroutines.Processor = (*WorkspaceSubroutine)(nil)
var _ subroutines.Finalizer = (*WorkspaceSubroutine)(nil)

const (
	WorkspaceSubroutineName      = "WorkspaceSubroutine"
	WorkspaceSubroutineFinalizer = "account.core.platform-mesh.io/finalizer"
)

type WorkspaceSubroutine struct {
	mgr     mcmanager.Manager
	limiter workqueue.TypedRateLimiter[*pmcorev1alpha1.Account]
}

func New(mgr mcmanager.Manager) (*WorkspaceSubroutine, error) {
	rl, err := ratelimiter.NewObjectRateLimiter[*pmcorev1alpha1.Account](
		ratelimiter.NewConfig())
	if err != nil {
		return nil, fmt.Errorf("creating RateLimiter: %w", err)
	}
	return &WorkspaceSubroutine{
		mgr:     mgr,
		limiter: rl,
	}, nil
}

func (r *WorkspaceSubroutine) GetName() string {
	return WorkspaceSubroutineName
}

func (r *WorkspaceSubroutine) Finalizers(_ ctrlruntimeclient.Object) []string {
	return []string{WorkspaceSubroutineFinalizer}
}

func (r *WorkspaceSubroutine) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	instance := obj.(*pmcorev1alpha1.Account)
	cn := clusteredname.MustGetClusteredName(ctx, obj)

	clusterName := multicluster.ClusterName(cn.ClusterID.String())

	cluster, err := r.mgr.GetCluster(ctx, clusterName)
	if err != nil {
		return subroutines.OK(), err
	}

	clusterClient := cluster.GetClient()

	ws := kcptenancyv1alpha1.Workspace{}
	if err := clusterClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: instance.Name}, &ws); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			r.limiter.Forget(instance)
			return subroutines.OK(), nil
		}
		return subroutines.OK(), err
	}

	if ws.GetDeletionTimestamp() != nil {
		return subroutines.StopWithRequeue(r.limiter.When(instance), "Waiting for Workspace deletion"), nil
	}

	if err := clusterClient.Delete(ctx, &ws); err != nil {
		return subroutines.OK(), err
	}

	return subroutines.StopWithRequeue(r.limiter.When(instance), "Waiting for Workspace deletion"), nil
}

func (r *WorkspaceSubroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	instance := obj.(*pmcorev1alpha1.Account)
	cn := clusteredname.MustGetClusteredName(ctx, obj)

	clusterName := multicluster.ClusterName(cn.ClusterID.String())

	clusterRef, err := r.mgr.GetCluster(ctx, clusterName)
	if err != nil {
		return subroutines.OK(), err
	}
	clusterClient := clusterRef.GetClient()

	workspaceTypeName := util.FlatWorkspaceTypeName(instance.Name)
	orgsClusterName := clusterName
	if instance.Spec.Type == pmcorev1alpha1.AccountTypeOrg {
		if err := util.CheckOrgPlacement(ctx, clusterRef.GetAPIReader()); err != nil {
			return subroutines.OK(), err
		}
	} else {
		accountInfo := &pmcorev1alpha1.AccountInfo{}
		if err := clusterClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: manageaccountinfo.DefaultAccountInfoName}, accountInfo); err != nil {
			if apierrors.IsNotFound(err) {
				return subroutines.StopWithRequeue(r.limiter.When(instance), "AccountInfo not found yet"), nil
			}

			return subroutines.OK(), err
		}

		if accountInfo.Spec.Organization.Name == "" {
			return subroutines.StopWithRequeue(r.limiter.When(instance), "AccountInfo organization name not set yet"), nil
		}
		// The AccountInfo here is the one of the Account that holds this
		// one: its kind has to allow this one's.
		if !mayHold(accountInfo.Spec.Account.Type, instance.Spec.Type) {
			return subroutines.OK(), fmt.Errorf("an Account of type %q cannot hold an Account of type %q", accountInfo.Spec.Account.Type, instance.Spec.Type)
		}
		orgsClusterName = multicluster.ClusterName(accountInfo.Spec.Organization.OriginClusterId)
		if orgsClusterName == "" {
			orgsClusterName = util.OrgsWorkspacePath
		}
		workspaceTypeName = util.FlatWorkspaceTypeName(accountInfo.Spec.Organization.Name)
	}

	// The type is set when the workspace is created and never after: kcp
	// does not change it, and workspaces created before the flat type keep
	// theirs.
	existing := &kcptenancyv1alpha1.Workspace{}
	err = clusterClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: instance.Name}, existing)
	switch {
	case err == nil:
		if _, err := controllerutil.CreateOrUpdate(ctx, clusterClient, existing, func() error {
			return controllerutil.SetOwnerReference(instance, existing, clusterClient.Scheme())
		}); err != nil {
			return subroutines.OK(), err
		}
		r.limiter.Forget(instance)
		return subroutines.OK(), nil
	case !apierrors.IsNotFound(err):
		return subroutines.OK(), err
	}

	ready, err := r.checkWorkspaceTypeReady(ctx, orgsClusterName, workspaceTypeName)
	if err != nil {
		return subroutines.OK(), err
	}
	if !ready {
		return subroutines.StopWithRequeue(r.limiter.When(instance), "Workspace type not ready yet"), nil
	}

	createdWorkspace := &kcptenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name},
		Spec: kcptenancyv1alpha1.WorkspaceSpec{
			Type: &kcptenancyv1alpha1.WorkspaceTypeReference{
				Name: kcptenancyv1alpha1.WorkspaceTypeName(workspaceTypeName),
				Path: util.OrgsWorkspacePath,
			},
		},
	}
	if err := controllerutil.SetOwnerReference(instance, createdWorkspace, clusterClient.Scheme()); err != nil {
		return subroutines.OK(), err
	}
	if err := clusterClient.Create(ctx, createdWorkspace); err != nil && !apierrors.IsAlreadyExists(err) {
		return subroutines.OK(), err
	}

	r.limiter.Forget(instance)
	return subroutines.OK(), nil
}

// WorkspaceTypes live in the workspace that holds the organization Account.
func (r *WorkspaceSubroutine) checkWorkspaceTypeReady(ctx context.Context, orgsClusterName multicluster.ClusterName, workspaceTypeName string) (bool, error) {
	cluster, err := r.mgr.GetCluster(ctx, orgsClusterName)
	if err != nil {
		return false, err
	}
	clusterClient := cluster.GetClient()

	log := logger.LoadLoggerFromContext(ctx)
	log.Info().Msg("Getting workspace using retrieved client")
	wst := &kcptenancyv1alpha1.WorkspaceType{}
	if err := clusterClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: workspaceTypeName}, wst); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}
	return conditionshelper.IsTrue(wst, conditionsapi.ReadyCondition), nil
}

// mayHold reports whether an Account of the kind parent may hold one of the
// kind child. Kinds without rules (types allow-listed on the webhook but not
// in accountkinds) are not checked.
func mayHold(parent, child pmcorev1alpha1.AccountType) bool {
	kinds := accountkinds.All()
	if _, ok := kinds[string(parent)]; !ok {
		return true
	}
	if _, ok := kinds[string(child)]; !ok {
		return true
	}
	return accountkinds.MayHold(kinds, string(parent), string(child))
}
