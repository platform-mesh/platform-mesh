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

package provider

import (
	"context"
	"fmt"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"

	"github.com/kcp-dev/logicalcluster/v3"
	mcclient "github.com/kcp-dev/multicluster-provider/client"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// providerWorkspaceType is the WorkspaceType of provider workspaces.
	providerWorkspaceType = "provider"
	// providerWorkspaceTypePath is the workspace of providerWorkspaceType.
	providerWorkspaceTypePath = "root"
)

// providerWorkspaceName formats the provider's workspace name as:
//
//	<Provider.Name>-<ClusterName(Provider)>.
func providerWorkspaceName(clusterName string, provider *pmprovidersv1alpha1.Provider) string {
	return fmt.Sprintf("%s-%s", provider.Name, string(clusterName))
}

// workspaceReconciler creates the provider workspace under root:providers and requeues
// until it is Ready. On deletion it deletes the workspace and requeues until it is gone.
type workspaceReconciler struct {
	kcpAdminClient  mcclient.ClusterClient
	providersWsPath logicalcluster.Path
}

func (r *workspaceReconciler) reconcile(ctx context.Context, _ ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (result, error) {
	log := ctrllog.FromContext(ctx)

	deleting := !provider.DeletionTimestamp.IsZero()

	clusterName, _ := mccontext.ClusterFrom(ctx)
	name := providerWorkspaceName(string(clusterName), provider)
	path := r.providersWsPath.Join(name)

	providersWsClient := r.kcpAdminClient.Cluster(r.providersWsPath)

	if deleting {
		ws := &kcptenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if err := providersWsClient.Delete(ctx, ws); err != nil {
			if apierrors.IsNotFound(err) {
				log.Info("Deleted provider workspace", "workspace", path.String())
				return result{}, nil
			}
			err = fmt.Errorf("delete workspace %s: %w", path, err)
			r.setFailed(provider, err)
			return result{}, err
		}
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderDeletingReason, fmt.Sprintf("Deleting workspace %s", path))
		return result{stop: true, requeueAfter: pollInterval}, nil
	}

	ws := &kcptenancyv1alpha1.Workspace{}
	err := providersWsClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, ws)
	if apierrors.IsNotFound(err) {
		ws = &kcptenancyv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kcptenancyv1alpha1.WorkspaceSpec{
				Type: &kcptenancyv1alpha1.WorkspaceTypeReference{
					Name: providerWorkspaceType,
					Path: providerWorkspaceTypePath,
				},
			},
		}
		err = providersWsClient.Create(ctx, ws)
		if err == nil {
			log.Info("Created provider workspace", "workspace", path.String())
		}
	}
	if err != nil && !apierrors.IsAlreadyExists(err) {
		err = fmt.Errorf("ensure workspace %s: %w", path, err)
		r.setFailed(provider, err)
		return result{}, err
	}

	if ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady {
		phase := string(ws.Status.Phase)
		if phase == "" {
			phase = "Scheduling"
		}
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderWorkspaceProvisioningReason, fmt.Sprintf("Workspace %s is %s", path, phase))
		return result{stop: true, requeueAfter: pollInterval}, nil
	}

	setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionTrue,
		pmprovidersv1alpha1.ProviderReadyReason, fmt.Sprintf("Workspace %s is Ready", path))
	return result{}, nil
}

func (r *workspaceReconciler) setFailed(provider *pmprovidersv1alpha1.Provider, err error) {
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionFalse,
		pmprovidersv1alpha1.ProviderWorkspaceFailedReason, err.Error())
}
