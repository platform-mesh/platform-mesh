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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ClientFor returns an administrator client scoped to one logical workspace,
// addressed by path or logical cluster name.
type ClientFor func(string) (ctrlruntimeclient.Client, error)

// Reconciler projects grants into the selected backend. A grant lives in the
// account workspace it governs, so its logical cluster is the projection target.
type Reconciler struct {
	ClientFor ClientFor
	Backend   string
	FGA       *FGA
}

// Policies reconciles binding eligibility in one workspace. The PoC still
// polls APIExportPolicy in configured workspaces; grants are watched instead.
func (r *Reconciler) Policies(ctx context.Context, workspace string) error {
	c, err := r.ClientFor(workspace)
	if err != nil {
		return err
	}
	var policies pmcorev1alpha1.APIExportPolicyList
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

// Reconcile projects one grant. c is a client for the grant's own workspace and
// cluster is that workspace's logical cluster name. Deleting the grant revokes it.
func (r *Reconciler) Reconcile(ctx context.Context, c ctrlruntimeclient.Client, cluster string, g *pmcorev1alpha1.AuthorizationGrant) error {
	deleting := !g.DeletionTimestamp.IsZero()
	if deleting && !slices.Contains(g.Finalizers, Finalizer) {
		return nil
	}
	if err := Validate(g); err != nil {
		if deleting {
			// Nothing valid was ever projected for this grant.
			return r.release(ctx, c, g)
		}
		return r.status(ctx, c, g, "InvalidIntent", "", err)
	}
	// Install the finalizer before any backend write, including during replay.
	if !deleting && !slices.Contains(g.Finalizers, Finalizer) {
		before := g.DeepCopy()
		g.Finalizers = append(g.Finalizers, Finalizer)
		return c.Patch(ctx, g, ctrlruntimeclient.MergeFrom(before))
	}
	// Grants govern account workspaces only. The account's own AccountInfo also
	// names its parent account workspace; organizations have none.
	var info pmcorev1alpha1.AccountInfo
	if !deleting {
		if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
			if apierrors.IsNotFound(err) {
				return r.status(ctx, c, g, "AccountInfoPending", "", fmt.Errorf("not an account workspace, or its AccountInfo is not created yet"))
			}
			return err
		}
	}
	message := ""
	var err error
	switch {
	case r.Backend == "rbac":
		targetClient, clientErr := r.ClientFor(cluster)
		if clientErr != nil {
			return r.status(ctx, c, g, "ProjectionFailed", "", clientErr)
		}
		err = (&RBAC{Client: targetClient}).Apply(ctx, g)
		if g.Spec.RoleRef == pmcorev1alpha1.AuthorizationGrantRoleOwner {
			message = "owner is not inherited by descendant workspaces on the rbac backend"
		}
	case r.Backend == "openfga" && r.FGA != nil:
		// Owner inheritance follows the parent relationship.
		if parent := info.Spec.ParentAccount; !deleting && parent != nil && parent.GeneratedClusterId != "" {
			if err := r.FGA.Parent(ctx, cluster, parent.GeneratedClusterId); err != nil {
				return r.status(ctx, c, g, "ProjectionFailed", "", err)
			}
		}
		err = r.FGA.Apply(ctx, g, cluster)
	default:
		err = fmt.Errorf("invalid backend")
	}
	if err != nil {
		return r.status(ctx, c, g, "ProjectionFailed", "", err)
	}
	if deleting {
		return r.release(ctx, c, g)
	}
	return r.status(ctx, c, g, "Reconciled", message, nil)
}

func (r *Reconciler) release(ctx context.Context, c ctrlruntimeclient.Client, g *pmcorev1alpha1.AuthorizationGrant) error {
	before := g.DeepCopy()
	g.Finalizers = slices.DeleteFunc(g.Finalizers, func(s string) bool { return s == Finalizer })
	return c.Patch(ctx, g, ctrlruntimeclient.MergeFrom(before))
}

func (r *Reconciler) status(ctx context.Context, c ctrlruntimeclient.Client, g *pmcorev1alpha1.AuthorizationGrant, reason, message string, cause error) error {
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
	if err := c.Status().Patch(ctx, g, ctrlruntimeclient.MergeFrom(before)); err != nil {
		return err
	}
	return cause
}
