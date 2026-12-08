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

package authorizationintent

import (
	"context"
	"fmt"
	"time"

	"go.platform-mesh.io/account-operator/pkg/clusteredname"
	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/kcpconfig"
	"go.platform-mesh.io/subroutines"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// CreatorAssignmentName names the creator's assignment in the account workspace.
	CreatorAssignmentName = "creator"
	// CreatedAnnotation records that the creator assignment was published once, so an
	// assignment deleted later is not recreated.
	CreatedAnnotation = "authz.platform-mesh.io/bootstrap-created"
)

// ClientFor returns a client for one logical cluster.
type ClientFor func(cluster string) (ctrlruntimeclient.Client, error)

// AuthorizationIntent publishes the creator's owner binding in the account workspace.
// The manager finds the Workspace through the core export, and ClientFor reaches
// the account workspace with the account operator's kcp credentials.
type AuthorizationIntent struct {
	Manager   mcmanager.Manager
	ClientFor ClientFor
}

// New returns the subroutine. Account workspaces are addressed with the
// operator's own kcp credentials, the ones its manager was created with.
func New(mgr mcmanager.Manager) *AuthorizationIntent {
	local := mgr.GetLocalManager()
	return &AuthorizationIntent{Manager: mgr, ClientFor: func(cluster string) (ctrlruntimeclient.Client, error) {
		cfg, err := kcpconfig.ForWorkspace(local.GetConfig(), cluster)
		if err != nil {
			return nil, err
		}
		return ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: local.GetScheme()})
	}}
}

func (s *AuthorizationIntent) GetName() string { return "AuthorizationIntent" }

// accountClient returns a client for the account's own workspace, or nil when
// it has not reached Initializing or Ready.
func (s *AuthorizationIntent) accountClient(ctx context.Context, account *pmcorev1alpha1.Account) (ctrlruntimeclient.Client, error) {
	cn := clusteredname.MustGetClusteredName(ctx, account)
	parent, err := s.Manager.GetCluster(ctx, multicluster.ClusterName(cn.ClusterID))
	if err != nil {
		return nil, fmt.Errorf("getting parent cluster: %w", err)
	}
	var ws kcptenancyv1alpha1.Workspace
	if err := parent.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: account.Name}, &ws); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("getting Account's Workspace: %w", err)
	}
	if ws.Spec.Cluster == "" || (ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseInitializing && ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady) {
		return nil, nil
	}
	c, err := s.ClientFor(ws.Spec.Cluster)
	if err != nil {
		return nil, fmt.Errorf("getting account workspace client: %w", err)
	}
	return c, nil
}

func (s *AuthorizationIntent) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	if account.Annotations[CreatedAnnotation] == "true" {
		return subroutines.OK(), nil
	}
	if account.Spec.Creator == nil || *account.Spec.Creator == "" {
		return subroutines.OK(), fmt.Errorf("account creator is required")
	}
	c, err := s.accountClient(ctx, account)
	if err != nil {
		return subroutines.OK(), err
	}
	if c == nil {
		return subroutines.StopWithRequeue(time.Second, "waiting for account workspace"), nil
	}
	const bootstrapLabel = "authz.platform-mesh.io/bootstrap"
	binding := pmauthorization.NewBinding(CreatorAssignmentName, pmauthorization.Owner, *account.Spec.Creator)
	binding.Labels[bootstrapLabel] = "true"
	if err := c.Create(ctx, binding); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return subroutines.OK(), err
		}
		var existing rbacv1.ClusterRoleBinding
		if err := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), &existing); err != nil {
			return subroutines.OK(), err
		}
		if role, _ := pmauthorization.RoleOf(&existing); role != pmauthorization.Owner || existing.Labels[bootstrapLabel] != "true" {
			return subroutines.OK(), fmt.Errorf("creator binding already exists without the bootstrap configuration")
		}
	}
	// The Account lifecycle persists metadata changes after Process.
	if account.Annotations == nil {
		account.Annotations = map[string]string{}
	}
	account.Annotations[CreatedAnnotation] = "true"
	return subroutines.OK(), nil
}
