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
	"slices"
	"strings"

	pmauthorizationv1alpha1 "go.platform-mesh.io/apis/authorization/v1alpha1"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ClientFor returns an administrator client scoped to one logical workspace,
// addressed by path or logical cluster name.
type ClientFor func(string) (ctrlruntimeclient.Client, error)

var ErrPermissionNotExpressible = errors.New("permission not expressible")

// AccountLister lists AccountInfos across all account workspaces. The core
// export's aggregate cache satisfies it.
type AccountLister interface {
	List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error
}

// Reconciler projects assignments into the selected backend. An assignment lives in the
// account workspace it governs, so its logical cluster is the projection target.
type Reconciler struct {
	ClientFor ClientFor
	Backend   string
	FGA       *FGA
	// Accounts enumerates the accounts a wildcard APIExportPolicy expression
	// matches. Only the RBAC backend projects policies.
	Accounts AccountLister
}

// Policies reconciles binding eligibility in one workspace. The PoC still
// polls APIExportPolicy in configured workspaces; assignments are watched instead.
func (r *Reconciler) Policies(ctx context.Context, workspace string) error {
	c, err := r.ClientFor(workspace)
	if err != nil {
		return err
	}
	var policies pmcorev1alpha1.APIExportPolicyList //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	if err := c.List(ctx, &policies); err != nil {
		// Policy intent is served by the system export, which is not bound in
		// every workspace.
		if meta.IsNoMatchError(err) {
			return nil
		}
		return err
	}
	var errs []error
	for i := range policies.Items {
		if err := r.Policy(ctx, c, &policies.Items[i]); err != nil {
			policy := &policies.Items[i]
			before := policy.DeepCopy()
			reason := "ProjectionFailed"
			if strings.HasPrefix(err.Error(), "UnsupportedCapability") {
				reason = "UnsupportedCapability"
			}
			meta.SetStatusCondition(&policy.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionFalse, Reason: reason, Message: err.Error(), ObservedGeneration: policy.Generation})
			if statusErr := c.Status().Patch(ctx, policy, ctrlruntimeclient.MergeFrom(before)); statusErr != nil {
				errs = append(errs, statusErr)
			}
			if !errors.Is(err, ErrUnsupportedCapability) {
				errs = append(errs, fmt.Errorf("policy %s: %w", policies.Items[i].Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Reconcile projects one assignment. c is a client for the assignment's own workspace and
// cluster is that workspace's logical cluster name. Deleting the assignment revokes it.
func (r *Reconciler) Reconcile(ctx context.Context, c ctrlruntimeclient.Client, cluster string, g *pmauthorizationv1alpha1.RoleAssignment) error {
	deleting := !g.DeletionTimestamp.IsZero()
	if deleting && !slices.Contains(g.Finalizers, pmauthorizationv1alpha1.RoleAssignmentFinalizer) {
		return nil
	}
	if err := validateRoleAssignment(g); err != nil {
		if deleting {
			// Nothing valid was ever projected for this assignment.
			return r.release(ctx, c, g)
		}
		return r.status(ctx, c, g, "InvalidIntent", "", err)
	}
	// Install the finalizer before any backend write, including during replay.
	if !deleting && !slices.Contains(g.Finalizers, pmauthorizationv1alpha1.RoleAssignmentFinalizer) {
		before := g.DeepCopy()
		g.Finalizers = append(g.Finalizers, pmauthorizationv1alpha1.RoleAssignmentFinalizer)
		return c.Patch(ctx, g, ctrlruntimeclient.MergeFrom(before))
	}
	// c reaches the assignment through the authorization export's virtual workspace,
	// which serves assignments only. AccountInfo and RBAC are read and written with
	// the projector's own credentials.
	target, err := r.ClientFor(cluster)
	if err != nil {
		return r.status(ctx, c, g, "ProjectionFailed", "", err)
	}
	// Role assignments govern account workspaces only, recognised by their AccountInfo.
	// An assignment being revoked may outlive it while the workspace is torn down.
	var info pmcorev1alpha1.AccountInfo
	hasInfo := true
	if err := target.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		if !apierrors.IsNotFound(err) {
			return err
		}
		hasInfo = false
	}
	if !deleting && !hasInfo {
		return r.status(ctx, c, g, "AccountInfoPending", "", fmt.Errorf("not an account workspace, or its AccountInfo is not created yet"))
	}
	message := ""
	switch {
	case r.Backend == "rbac":
		message, err = r.projectRBAC(ctx, c, target, cluster, g, &info, hasInfo)
	case r.Backend == "openfga" && r.FGA != nil:
		if deleting && !hasInfo {
			// The workspace is going away; pm-openfga-operator's account
			// terminator deletes every tuple on the account's roles.
			break
		}
		// Owner inheritance needs nothing from the projector: the parent
		// tuples come with the account lifecycle (pm-openfga-operator).
		account, accountErr := AccountFromInfo(&info)
		if accountErr != nil {
			reason := "AccountInfoPending"
			if errors.Is(accountErr, ErrStorePending) {
				reason = "StorePending"
			}
			return r.status(ctx, c, g, reason, "", accountErr)
		}
		err = r.FGA.ApplyRoleAssignment(ctx, account, g, target)
	default:
		err = fmt.Errorf("invalid backend")
	}
	if err != nil {
		return r.status(ctx, c, g, "ProjectionFailed", "", err)
	}
	if message != "" {
		return r.status(ctx, c, g, "PermissionNotExpressible", "", fmt.Errorf("%w: %s", ErrPermissionNotExpressible, message))
	}
	if deleting {
		return r.release(ctx, c, g)
	}
	return r.status(ctx, c, g, "Reconciled", message, nil)
}

// ParentClusterAnnotation records where the assignment's rights on its account's
// Account object were projected, for a revocation after the AccountInfo is
// gone. Rewriting it can only redirect the removal of objects named after this
// assignment's UID.
const ParentClusterAnnotation = "authorization.platform-mesh.io/parent-cluster"

// projectRBAC writes the assignment into native RBAC: its role in the account
// workspace, its rights on the Account object in the parent workspace, and,
// for owner, the materialized inheritance in every descendant account.
func (r *Reconciler) projectRBAC(ctx context.Context, c, target ctrlruntimeclient.Client, cluster string, g *pmauthorizationv1alpha1.RoleAssignment, info *pmcorev1alpha1.AccountInfo, hasInfo bool) (string, error) {
	deleting := !g.DeletionTimestamp.IsZero()
	var catalog Catalog
	if !deleting {
		// The role rules come from the workspace's APIBindings and their
		// ProviderPermissions, the inputs of the generated OpenFGA model.
		var err error
		if catalog, err = BuildCatalog(ctx, target, r.ClientFor); err != nil {
			return "", err
		}
	}
	if err := (&RBAC{Client: target}).ApplyRoleAssignment(ctx, g, catalog); err != nil {
		return "", err
	}
	// The account's Account object lives in the parent workspace. An
	// organization's lives in root:orgs, which pm-openfga-authz-webhook
	// authorizes against the orgs store, not the account roles: left out.
	parent := ""
	if deleting && !hasInfo {
		parent = g.Annotations[ParentClusterAnnotation]
	}
	if hasInfo && info.Spec.ParentAccount != nil {
		parent = info.Spec.Account.OriginClusterId
		if !deleting && g.Annotations[ParentClusterAnnotation] != parent {
			before := g.DeepCopy()
			if g.Annotations == nil {
				g.Annotations = map[string]string{}
			}
			g.Annotations[ParentClusterAnnotation] = parent
			if err := c.Patch(ctx, g, ctrlruntimeclient.MergeFrom(before)); err != nil {
				return "", err
			}
		}
	}
	if parent != "" {
		parentClient, err := r.ClientFor(parent)
		if err != nil {
			return "", err
		}
		if err := (&RBAC{Client: parentClient}).ApplyAccount(ctx, g, info.Spec.Account.Name); err != nil {
			return "", err
		}
	}
	// Owner is inherited by every descendant account, as in OpenFGA.
	if hasInfo && g.Spec.RoleRef == owner {
		if err := r.SyncInheritance(ctx, cluster); err != nil {
			return "", err
		}
	}
	if len(catalog.NotExpressible) > 0 {
		return "withheld, not expressible in RBAC: " + strings.Join(catalog.NotExpressible, ", "), nil
	}
	return "", nil
}

func (r *Reconciler) release(ctx context.Context, c ctrlruntimeclient.Client, g *pmauthorizationv1alpha1.RoleAssignment) error {
	before := g.DeepCopy()
	g.Finalizers = slices.DeleteFunc(g.Finalizers, func(s string) bool { return s == pmauthorizationv1alpha1.RoleAssignmentFinalizer })
	return c.Patch(ctx, g, ctrlruntimeclient.MergeFrom(before))
}

func (r *Reconciler) status(ctx context.Context, c ctrlruntimeclient.Client, g *pmauthorizationv1alpha1.RoleAssignment, reason, message string, cause error) error {
	before := g.DeepCopy()
	state := metav1.ConditionTrue
	if message == "" {
		message = "backend matches desired state"
	}
	if cause != nil {
		state = metav1.ConditionFalse
		message = cause.Error()
	}
	g.Status.ObservedGeneration = g.Generation
	meta.SetStatusCondition(&g.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: state, Reason: reason, Message: message, ObservedGeneration: g.Generation})
	if before.Status.ObservedGeneration == g.Status.ObservedGeneration && slices.Equal(before.Status.Conditions, g.Status.Conditions) {
		return cause
	}
	if err := c.Status().Patch(ctx, g, ctrlruntimeclient.MergeFrom(before)); err != nil {
		return err
	}
	return cause
}
