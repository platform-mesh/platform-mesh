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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
)

// AuthorizationIntent records creator access and waits for its projection before
// the Account becomes ready. The Account lifecycle runs finalizers in reverse
// order, so revocation can complete while the target workspace still exists.
type AuthorizationIntent struct{ Manager mcmanager.Manager }

func (s *AuthorizationIntent) GetName() string { return "AuthorizationIntent" }

func (s *AuthorizationIntent) Finalizers(ctrlruntimeclient.Object) []string {
	return []string{"core.platform-mesh.io/authorization-intent"}
}

func (s *AuthorizationIntent) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	cluster, err := s.Manager.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), err
	}
	c := cluster.GetClient()
	if account.Spec.Creator == nil || *account.Spec.Creator == "" {
		return subroutines.OK(), fmt.Errorf("account creator is required")
	}
	name := "bootstrap-" + string(account.UID)
	var grant pmcorev1alpha1.AuthorizationGrant
	if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &grant); apierrors.IsNotFound(err) {
		if account.Annotations["authz.platform-mesh.io/bootstrap-created"] == "true" {
			return subroutines.OK(), nil
		}
		grant = pmcorev1alpha1.AuthorizationGrant{
			ObjectMeta: metav1.ObjectMeta{
				Name:       name,
				Finalizers: []string{pmcorev1alpha1.AuthorizationGrantFinalizer},
				Labels:     map[string]string{"authz.platform-mesh.io/bootstrap": "true"},
			},
			Spec: pmcorev1alpha1.AuthorizationGrantSpec{
				AccountRef:  pmcorev1alpha1.GrantAccountReference{Name: account.Name, UID: string(account.UID)},
				Subject:     pmcorev1alpha1.GrantSubject{Kind: "User", Name: *account.Spec.Creator},
				RoleRef:     "account-editor",
				Propagation: "Local",
				State:       "Active",
			},
		}
		if err := c.Create(ctx, &grant); err != nil {
			return subroutines.OK(), err
		}
	} else if err != nil {
		return subroutines.OK(), err
	}
	if !meta.IsStatusConditionTrue(grant.Status.Conditions, "Reconciled") || grant.Status.ObservedGeneration != grant.Generation {
		return subroutines.StopWithRequeue(time.Second, "waiting for authorization intent"), nil
	}
	if account.Annotations["authz.platform-mesh.io/bootstrap-created"] != "true" {
		// The Account lifecycle persists metadata changes after Process.
		if account.Annotations == nil {
			account.Annotations = map[string]string{}
		}
		account.Annotations["authz.platform-mesh.io/bootstrap-created"] = "true"
	}
	return subroutines.OK(), nil
}

func (s *AuthorizationIntent) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	cluster, err := s.Manager.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), err
	}
	c := cluster.GetClient()
	var grants pmcorev1alpha1.AuthorizationGrantList
	if err := c.List(ctx, &grants); err != nil {
		return subroutines.OK(), err
	}
	pending := false
	for i := range grants.Items {
		grant := &grants.Items[i]
		if grant.Spec.AccountRef.Name != account.Name || grant.Spec.AccountRef.UID != string(account.UID) {
			continue
		}
		pending = true
		if grant.DeletionTimestamp.IsZero() {
			if err := c.Delete(ctx, grant, ctrlruntimeclient.Preconditions{UID: &grant.UID}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return subroutines.OK(), err
			}
		}
	}
	// The projector removes its finalizer only after backend cleanup. Keep the
	// workspace around until it has released all grants for this Account UID.
	if pending {
		return subroutines.StopWithRequeue(time.Second, "waiting for authorization cleanup"), nil
	}
	return subroutines.OK(), nil
}
