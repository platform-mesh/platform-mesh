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

package connection

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	authorizationv1 "k8s.io/api/authorization/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// stubRenewalCheck returns a step whose check returns allowed and err, and
// sets *checked when it runs.
func stubRenewalCheck(allowed bool, err error, checked *bool) *renewalCheckReconciler {
	return &renewalCheckReconciler{
		canRequestOwnToken: func(context.Context, ctrlruntimeclient.Client, *pmprovidersv1alpha1.Connection) (bool, error) {
			if checked != nil {
				*checked = true
			}
			return allowed, err
		},
	}
}

func TestRenewalCheckReconcilerAllowed(t *testing.T) {
	fx := newFixture(t, "https://provider.example")

	res, err := stubRenewalCheck(true, nil, nil).reconcile(testCtx(t), newFakeClient(t, fx.conn), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionTokenRenewalAllowed, metav1.ConditionTrue, pmprovidersv1alpha1.ConnectionTokenRequestAllowedReason)
}

func TestRenewalCheckReconcilerForbiddenGoesOn(t *testing.T) {
	fx := newFixture(t, "https://provider.example")

	res, err := stubRenewalCheck(false, nil, nil).reconcile(testCtx(t), newFakeClient(t, fx.conn), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res, "delivery must go on")
	c := requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionTokenRenewalAllowed, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionTokenRequestForbiddenReason)
	assert.Contains(t, c.Message, "default/p-provider")
}

func TestRenewalCheckReconcilerCheckFailedGoesOn(t *testing.T) {
	fx := newFixture(t, "https://provider.example")

	res, err := stubRenewalCheck(false, errors.New("forbidden"), nil).reconcile(testCtx(t), newFakeClient(t, fx.conn), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res, "delivery must go on")
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionTokenRenewalAllowed, metav1.ConditionUnknown, pmprovidersv1alpha1.ConnectionTokenRenewalCheckFailedReason)
}

func TestRenewalCheckReconcilerSkipsOnDeletion(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	fx.conn.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	checked := false

	res, err := stubRenewalCheck(true, nil, &checked).reconcile(testCtx(t), nil, fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	assert.False(t, checked)
	assert.Nil(t, apimeta.FindStatusCondition(fx.conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionTokenRenewalAllowed))
}

// reviewClient returns a client that answers a LocalSubjectAccessReview with
// allowed, or fails with err. It saves the review in *got.
func reviewClient(t *testing.T, allowed bool, err error, got **authorizationv1.LocalSubjectAccessReview) ctrlruntimeclient.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(_ context.Context, _ ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, _ ...ctrlruntimeclient.CreateOption) error {
			review, ok := obj.(*authorizationv1.LocalSubjectAccessReview)
			require.True(t, ok, "unexpected Create of %T", obj)
			*got = review.DeepCopy()
			if err != nil {
				return err
			}
			review.Status.Allowed = allowed
			return nil
		},
	}).Build()
}

func TestDefaultCanRequestOwnTokenAsksForTheServiceAccount(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	var got *authorizationv1.LocalSubjectAccessReview

	allowed, err := defaultCanRequestOwnToken(clusterCtx(t), reviewClient(t, true, nil, &got), fx.conn)
	require.NoError(t, err)
	assert.True(t, allowed)

	require.NotNil(t, got)
	assert.Equal(t, "default", got.Namespace)
	assert.Equal(t, "system:serviceaccount:default:p-provider", got.Spec.User)
	assert.ElementsMatch(t, []string{"system:serviceaccounts", "system:serviceaccounts:default", "system:authenticated"}, got.Spec.Groups)
	assert.Equal(t, authorizationv1.ExtraValue{"test-cluster"}, got.Spec.Extra["authentication.kcp.io/cluster-name"])
	assert.Equal(t, authorizationv1.ExtraValue{"cluster:test-cluster"}, got.Spec.Extra["authentication.kcp.io/scopes"])
	assert.Equal(t, &authorizationv1.ResourceAttributes{
		Namespace:   "default",
		Verb:        "create",
		Version:     "v1",
		Resource:    "serviceaccounts",
		Subresource: "token",
		Name:        "p-provider",
	}, got.Spec.ResourceAttributes)
}

func TestDefaultCanRequestOwnTokenDenied(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	var got *authorizationv1.LocalSubjectAccessReview

	allowed, err := defaultCanRequestOwnToken(clusterCtx(t), reviewClient(t, false, nil, &got), fx.conn)
	require.NoError(t, err)
	assert.False(t, allowed)
}

func TestDefaultCanRequestOwnTokenFails(t *testing.T) {
	fx := newFixture(t, "https://provider.example")
	boom := errors.New("boom")
	var got *authorizationv1.LocalSubjectAccessReview

	_, err := defaultCanRequestOwnToken(clusterCtx(t), reviewClient(t, false, boom, &got), fx.conn)
	assert.ErrorIs(t, err, boom)
}
