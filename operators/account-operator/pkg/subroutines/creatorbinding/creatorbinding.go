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

package creatorbinding

import (
	"context"
	"fmt"
	"slices"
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

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// BindingName names the creator's binding in the account workspace.
const BindingName = "creator"

// ClientFor returns a client for one logical cluster.
type ClientFor func(cluster string) (ctrlruntimeclient.Client, error)

// CreatorBinding publishes the creator's owner binding in the account workspace.
// The manager finds the Workspace through the core export, and ClientFor reaches
// the account workspace with the account operator's kcp credentials.
type CreatorBinding struct {
	Manager   mcmanager.Manager
	ClientFor ClientFor
}

// New returns the subroutine. Account workspaces are addressed with the
// operator's own kcp credentials, the ones its manager was created with.
func New(mgr mcmanager.Manager) *CreatorBinding {
	local := mgr.GetLocalManager()
	return &CreatorBinding{Manager: mgr, ClientFor: func(cluster string) (ctrlruntimeclient.Client, error) {
		cfg, err := kcpconfig.ForWorkspace(local.GetConfig(), cluster)
		if err != nil {
			return nil, err
		}
		return ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: local.GetScheme()})
	}}
}

func (s *CreatorBinding) GetName() string { return "CreatorBinding" }

// accountClient returns a client for the account's own workspace, or nil when
// it has not reached Initializing or Ready. bound is false when the workspace
// is Ready without the binding of the authorization export, which new
// workspaces get while they initialize.
func (s *CreatorBinding) accountClient(ctx context.Context, account *pmcorev1alpha1.Account) (c ctrlruntimeclient.Client, bound bool, err error) {
	cn := clusteredname.MustGetClusteredName(ctx, account)
	parent, err := s.Manager.GetCluster(ctx, multicluster.ClusterName(cn.ClusterID))
	if err != nil {
		return nil, false, fmt.Errorf("getting parent cluster: %w", err)
	}
	var ws kcptenancyv1alpha1.Workspace
	if err := parent.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: account.Name}, &ws); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("getting Account's Workspace: %w", err)
	}
	if ws.Spec.Cluster == "" || (ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseInitializing && ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady) {
		return nil, false, nil
	}
	c, err = s.ClientFor(ws.Spec.Cluster)
	if err != nil {
		return nil, false, fmt.Errorf("getting account workspace client: %w", err)
	}
	if ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady {
		return c, true, nil
	}
	var bindings kcpapisv1alpha2.APIBindingList
	if err := c.List(ctx, &bindings); err != nil {
		return nil, false, fmt.Errorf("listing APIBindings of the account workspace: %w", err)
	}
	return c, slices.ContainsFunc(bindings.Items, func(binding kcpapisv1alpha2.APIBinding) bool {
		export := binding.Spec.Reference.Export
		return export != nil && export.Name == pmauthorization.GroupName
	}), nil
}

func (s *CreatorBinding) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	if account.Annotations[pmauthorization.CreatorPublishedAnnotation] == "true" {
		return subroutines.OK(), nil
	}
	if account.Spec.Creator == nil || *account.Spec.Creator == "" {
		return subroutines.OK(), fmt.Errorf("account creator is required")
	}
	c, bound, err := s.accountClient(ctx, account)
	if err != nil {
		return subroutines.OK(), err
	}
	if c == nil {
		return subroutines.StopWithRequeue(time.Second, "waiting for account workspace"), nil
	}
	if !bound {
		// The workspace is of an earlier release. The platform-mesh-operator
		// imports its roles before it binds the export, and marks the Account:
		// a creator who was removed must not become an owner again.
		return subroutines.StopWithRequeue(5*time.Second, "waiting for the roles of the account to be imported"), nil
	}
	binding := pmauthorization.NewBinding(BindingName, pmauthorization.Owner, *account.Spec.Creator)
	binding.Labels[pmauthorization.CreatorLabel] = "true"
	if err := c.Create(ctx, binding); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return subroutines.OK(), err
		}
		var existing rbacv1.ClusterRoleBinding
		if err := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), &existing); err != nil {
			return subroutines.OK(), err
		}
		if role, _ := pmauthorization.RoleOf(&existing); role != pmauthorization.Owner ||
			existing.Labels[pmauthorization.CreatorLabel] != "true" || !existing.DeletionTimestamp.IsZero() ||
			!slices.Contains(existing.Subjects, binding.Subjects[0]) {
			return subroutines.OK(), fmt.Errorf("existing creator binding does not assign the owner role to the Account creator")
		}
	}
	// The Account lifecycle persists metadata changes after Process.
	if account.Annotations == nil {
		account.Annotations = map[string]string{}
	}
	account.Annotations[pmauthorization.CreatorPublishedAnnotation] = "true"
	return subroutines.OK(), nil
}
