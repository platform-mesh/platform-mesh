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

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
)

// ClientFor returns a client for one logical workspace, addressed by path or
// logical cluster name.
type ClientFor func(string) (ctrlruntimeclient.Client, error)

// Workspaces hands out per-workspace clients, one per APIExport virtual
// workspace. The projector holds no kcp admin credentials: each client reaches
// only what its export serves or claims in workspaces that bind it.
type Workspaces struct {
	// Authorization serves the export's claimed, labelled ClusterRoles and
	// ClusterRoleBindings (read-write).
	Authorization ClientFor
	// System serves APIExportPolicies (read-write).
	System ClientFor
	// Core serves AccountInfos and its claimed APIBindings and
	// APIResourceSchemas (read-only).
	Core ClientFor
	// Providers serves ProviderPermissions (read-only).
	Providers ClientFor
}

// AllFrom returns Workspaces that serve every export with one ClientFor.
func AllFrom(clientFor ClientFor) Workspaces {
	return Workspaces{Authorization: clientFor, System: clientFor, Core: clientFor, Providers: clientFor}
}

// Lister lists objects across all workspaces an export reaches. The aggregate
// cache of an APIExport provider satisfies it.
type Lister interface {
	List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error
}

// Reconciler synchronizes account authorization from workspace bindings.
type Reconciler struct {
	Workspaces Workspaces
	Backend    pmauthorization.Backend
	FGA        *FGA
	// Accounts lists AccountInfos to expand wildcard APIExportPolicy expressions.
	Accounts Lister
	// Policies lists APIExportPolicies wherever the system export is bound.
	// Only the RBAC backend projects policies.
	Policies Lister
}

// ReconcilePolicies reconciles binding eligibility for every APIExportPolicy.
// Policies are still polled; assignments are watched instead.
func (r *Reconciler) ReconcilePolicies(ctx context.Context) error {
	if r.Policies == nil {
		return fmt.Errorf("policy listing is not configured")
	}
	var policies pmcorev1alpha1.APIExportPolicyList //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	if err := r.Policies.List(ctx, &policies); err != nil {
		return err
	}
	var errs []error
	for i := range policies.Items {
		policy := &policies.Items[i]
		c, err := r.Workspaces.System(logicalcluster.From(policy).String())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := r.Policy(ctx, c, policy); err != nil {
			before := policy.DeepCopy()
			reason := "ProjectionFailed"
			if errors.Is(err, ErrUnsupportedCapability) {
				reason = "UnsupportedCapability"
			}
			meta.SetStatusCondition(&policy.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse, Reason: reason, Message: err.Error(), ObservedGeneration: policy.Generation})
			if statusErr := c.Status().Patch(ctx, policy, ctrlruntimeclient.MergeFrom(before)); statusErr != nil {
				errs = append(errs, statusErr)
			}
			if !errors.Is(err, ErrUnsupportedCapability) {
				errs = append(errs, fmt.Errorf("policy %s|%s: %w", logicalcluster.From(policy), policy.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// ReconcileWorkspace reads the current assignments from one account workspace.
func (r *Reconciler) ReconcileWorkspace(ctx context.Context, cluster string) error {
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

	switch r.Backend {
	case pmauthorization.BackendKube:
		return r.syncRBAC(ctx, target, cluster, &info, parentAccount, assignments)
	case pmauthorization.BackendOpenFGA:
		account, err := AccountFromInfo(&info)
		if err != nil {
			return err
		}
		return r.FGA.Sync(ctx, account, assignments)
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

func (r *Reconciler) syncRBAC(ctx context.Context, target ctrlruntimeclient.Client, cluster string, info *pmcorev1alpha1.AccountInfo, account *pmcorev1alpha1.Account, assignments []rbacv1.ClusterRoleBinding) error {
	catalog, err := BuildCatalog(ctx, r.Workspaces, cluster)
	if err != nil {
		return err
	}
	if err := (&RBAC{Client: target}).EnsureRoles(ctx, catalog); err != nil {
		return err
	}
	if err := r.syncInherited(ctx, target, info); err != nil {
		return err
	}
	// Organization Accounts are authorized against the orgs store.
	if account == nil {
		return nil
	}
	parentClient, err := r.Workspaces.Authorization(info.Spec.Account.OriginClusterId)
	if err != nil {
		return err
	}
	return (&RBAC{Client: parentClient}).ApplyAccount(ctx, account, assignments)
}
