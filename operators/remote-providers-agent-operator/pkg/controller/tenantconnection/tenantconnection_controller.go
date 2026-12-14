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

// Package tenantconnection holds the TenantConnection controller. It keeps a
// TenantConnection for each kubeconfig Secret the server writes, and renews
// the token in each Secret before it expires.
package tenantconnection

import (
	"context"
	"errors"
	"fmt"
	"time"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Finalizer is set on every TenantConnection so that deleting it also
// deletes its kubeconfig Secret.
const Finalizer = "remote.providers.platform-mesh.io/kubeconfig-secret"

// Defaults for the token-renewal reconciler.
const (
	// DefaultSATokenTTL is the lifetime requested from kcp's
	// TokenRequest API for each renewed ServiceAccount token.
	DefaultSATokenTTL = 1 * time.Hour

	// DefaultRenewalThresholdFraction is the fraction of a token's lifetime
	// left at which the reconciler renews it. With 0.2, it renews once less
	// than 20% of the token's lifetime is left.
	DefaultRenewalThresholdFraction = 0.2
)

// Reconciler keeps TenantConnections in line with the kubeconfig Secrets
// the remote providers agent server writes, and renews the
// ServiceAccount token stored in each Secret before it expires.
type Reconciler struct {
	Client ctrlruntimeclient.Client
	Scheme *runtime.Scheme

	// Namespace holds the kubeconfig Secrets.
	Namespace string

	// TTL requested from TokenRequest. Zero means DefaultSATokenTTL.
	TTL time.Duration

	// RenewalThresholdFraction is the fraction of a token's lifetime left at
	// which it is renewed. Zero means DefaultRenewalThresholdFraction.
	RenewalThresholdFraction float64

	// AllowPrivateKCPAddresses lets renewal connect to kcp on loopback,
	// private and link-local addresses.
	AllowPrivateKCPAddresses bool
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Kubeconfig Secrets are owned by the Tenant, not the
	// TenantConnection, and may exist before it: map them to their
	// TenantConnection by label.
	hasTenantConnectionLabel := predicate.NewPredicateFuncs(func(o ctrlruntimeclient.Object) bool {
		return o.GetLabels()[remotev1alpha1.TenantConnectionLabelKey] != ""
	})
	return ctrl.NewControllerManagedBy(mgr).
		Named("tenantconnection").
		For(&remotev1alpha1.TenantConnection{}).
		Watches(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(r.secretToTenantConnection),
			builder.WithPredicates(hasTenantConnectionLabel)).
		Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("controller", "tenantconnection").
		ChildLogger("name", req.Name)
	ctx = logger.SetLoggerInContext(ctx, log)

	secret, err := r.findKubeconfigSecret(ctx, req.Name)
	if err != nil {
		return ctrl.Result{}, err
	}

	tenantConn := &remotev1alpha1.TenantConnection{}
	if err := r.Client.Get(ctx, req.NamespacedName, tenantConn); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("get TenantConnection: %w", err)
		}
		// No TenantConnection yet: create one for a live Secret. Its
		// creation triggers the next reconciliation.
		if secret == nil || !secret.DeletionTimestamp.IsZero() {
			return ctrl.Result{}, nil
		}
		if err := r.createTenantConnection(ctx, req.Name, secret); err != nil {
			return ctrl.Result{}, err
		}
		log.Info().Str("secret", secret.Name).Msg("created TenantConnection for kubeconfig Secret")
		return ctrl.Result{}, nil
	}
	old := tenantConn.DeepCopy()

	result, reconcileErr := r.reconcile(ctx, tenantConn, secret)

	if err := commit(ctx, r.Client, old, tenantConn); err != nil {
		return ctrl.Result{}, errors.Join(reconcileErr, err)
	}
	if reconcileErr != nil {
		return ctrl.Result{}, reconcileErr
	}
	return result, nil
}

// commit patches the finalizers and the status of tenantConn if they differ from old.
func commit(ctx context.Context, cl ctrlruntimeclient.Client, old, tenantConn *remotev1alpha1.TenantConnection) error {
	if !equality.Semantic.DeepEqual(old.Finalizers, tenantConn.Finalizers) {
		// The finalizer list is replaced as a whole, so guard it with the resourceVersion.
		patch := ctrlruntimeclient.MergeFromWithOptions(old, ctrlruntimeclient.MergeFromWithOptimisticLock{})
		if err := cl.Patch(ctx, tenantConn.DeepCopy(), patch); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return fmt.Errorf("patch TenantConnection finalizers: %w", err)
		}
		if !tenantConn.DeletionTimestamp.IsZero() && len(tenantConn.Finalizers) == 0 {
			// The TenantConnection is gone.
			return nil
		}
	}

	if !equality.Semantic.DeepEqual(old.Status, tenantConn.Status) {
		base := tenantConn.DeepCopy()
		base.Status = old.Status
		if err := cl.Status().Patch(ctx, tenantConn.DeepCopy(), ctrlruntimeclient.MergeFrom(base)); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return fmt.Errorf("patch TenantConnection status: %w", err)
		}
	}
	return nil
}

// findKubeconfigSecret returns the kubeconfig Secret labelled for the
// TenantConnection name, or nil if there is none.
func (r *Reconciler) findKubeconfigSecret(ctx context.Context, name string) (*corev1.Secret, error) {
	var list corev1.SecretList
	if err := r.Client.List(ctx, &list, ctrlruntimeclient.InNamespace(r.Namespace), ctrlruntimeclient.MatchingLabels{
		remotev1alpha1.KubeconfigLabelKey:       "true",
		remotev1alpha1.TenantConnectionLabelKey: name,
	}); err != nil {
		return nil, fmt.Errorf("list kubeconfig Secrets: %w", err)
	}
	switch len(list.Items) {
	case 0:
		return nil, nil
	case 1:
		return &list.Items[0], nil
	default:
		return nil, reconcile.TerminalError(fmt.Errorf("%d kubeconfig Secrets labelled for TenantConnection %q, expected one", len(list.Items), name))
	}
}

// createTenantConnection creates the TenantConnection for a kubeconfig
// Secret written by the remote providers agent server. Like the Secret,
// it is owned by the Tenant, so offboarding removes both.
func (r *Reconciler) createTenantConnection(ctx context.Context, name string, secret *corev1.Secret) error {
	tenantName := secret.Labels[remotev1alpha1.TenantLabelKey]
	owner := metav1.GetControllerOf(secret)
	if tenantName == "" || owner == nil || owner.Kind != "Tenant" || owner.Name != tenantName {
		return reconcile.TerminalError(fmt.Errorf("kubeconfig Secret %q is not owned by the Tenant named in its %s label", secret.Name, remotev1alpha1.TenantLabelKey))
	}
	tenantConn := &remotev1alpha1.TenantConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{remotev1alpha1.TenantLabelKey: tenantName},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: owner.APIVersion,
				Kind:       owner.Kind,
				Name:       owner.Name,
				UID:        owner.UID,
			}},
		},
		Spec: remotev1alpha1.TenantConnectionSpec{
			TenantRef:           corev1.LocalObjectReference{Name: tenantName},
			KubeconfigSecretRef: &corev1.SecretReference{Name: secret.Name, Namespace: secret.Namespace},
		},
	}
	if err := r.Client.Create(ctx, tenantConn); err != nil {
		return fmt.Errorf("create TenantConnection: %w", err)
	}
	return nil
}

func (r *Reconciler) secretToTenantConnection(_ context.Context, o ctrlruntimeclient.Object) []reconcile.Request {
	name := o.GetLabels()[remotev1alpha1.TenantConnectionLabelKey]
	if name == "" || o.GetNamespace() != r.Namespace {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: name}}}
}

func (r *Reconciler) ttl() time.Duration {
	if r.TTL <= 0 {
		return DefaultSATokenTTL
	}
	return r.TTL
}

func (r *Reconciler) renewalThresholdFraction() float64 {
	if r.RenewalThresholdFraction <= 0 {
		return DefaultRenewalThresholdFraction
	}
	return r.RenewalThresholdFraction
}
