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

package subroutines

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestAccountFenceWaitsForAdmissionAndInFlightRequests(t *testing.T) {
	scheme := rolloutScheme(t)
	require.NoError(t, admissionregistrationv1.AddToScheme(scheme))
	issuer := fake.NewClientBuilder().WithScheme(scheme).Build()
	enforcing := false
	consumer := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(_ context.Context, _ ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
			require.IsType(t, &pmcorev1alpha1.Account{}, obj)
			require.Len(t, opts, 1)
			if !enforcing {
				return nil
			}
			return apierrors.NewForbidden(schema.GroupResource{Group: pmcorev1alpha1.GroupName, Resource: "accounts"}, obj.GetName(), fmt.Errorf("%s", accountFenceMessage))
		},
	}).Build()
	instance := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Name: "mesh", UID: "mesh-uid"}}
	inventory := &authorizationInventory{orgs: consumer}
	now := time.Now()

	ready, err := observeAccountFence(t.Context(), issuer, instance, inventory, now)
	require.ErrorContains(t, err, "waiting for kcp")
	require.False(t, ready)
	enforcing = true
	ready, err = observeAccountFence(t.Context(), issuer, instance, inventory, now)
	require.NoError(t, err)
	require.False(t, ready)
	ready, err = observeAccountFence(t.Context(), issuer, instance, inventory, now.Add(accountRequestDrainTime-time.Second))
	require.NoError(t, err)
	require.False(t, ready)
	ready, err = observeAccountFence(t.Context(), issuer, instance, inventory, now.Add(accountRequestDrainTime))
	require.NoError(t, err)
	require.True(t, ready)

	other := instance.DeepCopy()
	other.UID = "other"
	require.ErrorContains(t, deleteAccountFence(t.Context(), issuer, other), "different rollout")
	require.NoError(t, deleteAccountFence(t.Context(), issuer, instance))
	require.NoError(t, deleteAccountFence(t.Context(), issuer, instance))
}
