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
	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/kcpconfig"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// CreatorGrantName names the creator's grant in the account workspace.
	CreatorGrantName = "creator"
	// CreatedAnnotation records that the creator grant was published once, so a
	// grant deleted later is not recreated.
	CreatedAnnotation = "authz.platform-mesh.io/bootstrap-created"
)

// ClientFor returns a client for one logical cluster that serves the
// authorization.platform-mesh.io API.
type ClientFor func(cluster string) (ctrlruntimeclient.Client, error)

// AuthorizationIntent grants the creator owner access inside the new account
// workspace and waits for its projection before the Account becomes ready. The
// Account lifecycle runs finalizers in reverse order, so grant cleanup completes
// while the target workspace still exists.
//
// The Manager watches the core.platform-mesh.io export and is used to find the
// Account's Workspace. Grants belong to authorization.platform-mesh.io, which
// that export's virtual workspace does not serve, so the account workspace is
// reached through ClientFor.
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

func (s *AuthorizationIntent) Finalizers(ctrlruntimeclient.Object) []string {
	return []string{"core.platform-mesh.io/authorization-intent"}
}

// accountClient returns a client for the account's own workspace, or nil when
// there is none. With usable set it also returns nil until the workspace is
// initializing or ready.
func (s *AuthorizationIntent) accountClient(ctx context.Context, account *pmcorev1alpha1.Account, usable bool) (ctrlruntimeclient.Client, error) {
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
	if ws.Spec.Cluster == "" || (usable && ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseInitializing && ws.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady) {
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
	if account.Spec.Creator == nil || *account.Spec.Creator == "" {
		return subroutines.OK(), fmt.Errorf("account creator is required")
	}
	c, err := s.accountClient(ctx, account, true)
	if err != nil {
		return subroutines.OK(), err
	}
	if c == nil {
		return subroutines.StopWithRequeue(time.Second, "waiting for account workspace"), nil
	}
	var grant pmauthorizationv1alpha1.RoleAssignment
	if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: CreatorGrantName}, &grant); apierrors.IsNotFound(err) {
		if account.Annotations[CreatedAnnotation] == "true" {
			// Deleting the creator grant revoked it; do not restore access.
			return subroutines.OK(), nil
		}
		grant = pmauthorizationv1alpha1.RoleAssignment{
			ObjectMeta: metav1.ObjectMeta{
				Name:   CreatorGrantName,
				Labels: map[string]string{"authz.platform-mesh.io/bootstrap": "true"},
			},
			Spec: pmauthorizationv1alpha1.RoleAssignmentSpec{
				Subject: pmauthorizationv1alpha1.RoleAssignmentSubject{Kind: "User", Name: *account.Spec.Creator},
				RoleRef: pmauthorizationv1alpha1.RoleAssignmentRoleOwner,
			},
		}
		if err := c.Create(ctx, &grant); err != nil {
			return subroutines.OK(), err
		}
	} else if err != nil {
		return subroutines.OK(), err
	}
	if account.Annotations[CreatedAnnotation] == "true" {
		return subroutines.OK(), nil
	}
	if !meta.IsStatusConditionTrue(grant.Status.Conditions, "Reconciled") || grant.Status.ObservedGeneration != grant.Generation {
		return subroutines.StopWithRequeue(time.Second, "waiting for authorization intent"), nil
	}
	// The Account lifecycle persists metadata changes after Process.
	if account.Annotations == nil {
		account.Annotations = map[string]string{}
	}
	account.Annotations[CreatedAnnotation] = "true"
	return subroutines.OK(), nil
}

// Finalize revokes every grant in the account workspace and waits until the
// projector has released them, before the workspace itself is deleted.
func (s *AuthorizationIntent) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	c, err := s.accountClient(ctx, account, false)
	if err != nil {
		return subroutines.OK(), err
	}
	if c == nil {
		// No scheduled workspace, so no grant in it was ever projected.
		return subroutines.OK(), nil
	}
	var grants pmauthorizationv1alpha1.RoleAssignmentList
	if err := c.List(ctx, &grants); err != nil {
		return subroutines.OK(), err
	}
	for i := range grants.Items {
		grant := &grants.Items[i]
		if grant.DeletionTimestamp.IsZero() {
			if err := c.Delete(ctx, grant, ctrlruntimeclient.Preconditions{UID: &grant.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return subroutines.OK(), err
			}
		}
	}
	if len(grants.Items) > 0 {
		return subroutines.StopWithRequeue(time.Second, "waiting for authorization cleanup"), nil
	}
	return subroutines.OK(), nil
}
