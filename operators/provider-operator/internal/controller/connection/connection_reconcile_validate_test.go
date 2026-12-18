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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestValidateReconcilerAcceptsUsableToken(t *testing.T) {
	fx := newFixture(t, "https://provider.example")

	res, err := (&validateReconciler{}).reconcile(context.Background(), newFakeClient(t, fx.conn, fx.secret), fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionValid, metav1.ConditionTrue, pmprovidersv1alpha1.ConnectionValidReason)
}

func TestValidateReconcilerStopsOnUnusableToken(t *testing.T) {
	tests := []struct {
		name       string
		noSecret   bool
		secretData map[string][]byte
		wantReason string
	}{
		{name: "Secret missing", noSecret: true, wantReason: pmprovidersv1alpha1.ConnectionRegistrationTokenSecretMissingReason},
		{name: "key empty", secretData: map[string][]byte{"registrationToken": nil}, wantReason: pmprovidersv1alpha1.ConnectionRegistrationTokenSecretMissingReason},
		{name: "token does not parse", secretData: map[string][]byte{"registrationToken": []byte("not-a-pmrt1-token")}, wantReason: pmprovidersv1alpha1.ConnectionInvalidRegistrationTokenReason},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := newFixture(t, "https://provider.example")
			setKubeconfigDelivered(fx.conn, metav1.ConditionTrue, pmprovidersv1alpha1.ConnectionHandshakeSucceededReason, "delivered before")
			var cl ctrlruntimeclient.Client
			if tc.noSecret {
				cl = newFakeClient(t, fx.conn)
			} else {
				fx.secret.Data = tc.secretData
				cl = newFakeClient(t, fx.conn, fx.secret)
			}

			res, err := (&validateReconciler{}).reconcile(context.Background(), cl, fx.conn)
			require.NoError(t, err)

			assert.Equal(t, result{stop: true, requeueAfter: retryRejected}, res)
			requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionValid, metav1.ConditionFalse, tc.wantReason)
			assert.Nil(t, apimeta.FindStatusCondition(fx.conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered),
				"KubeconfigDelivered is cleared")
		})
	}
}

func TestValidateReconcilerStopsOnNonHTTPSURL(t *testing.T) {
	for _, u := range []string{"http://provider.example", "provider.example", "https://", ":"} {
		t.Run(u, func(t *testing.T) {
			fx := newFixture(t, u)

			res, err := (&validateReconciler{}).reconcile(context.Background(), newFakeClient(t, fx.conn, fx.secret), fx.conn)
			require.NoError(t, err)

			assert.Equal(t, result{stop: true}, res, "a changed url triggers a reconciliation itself")
			requireCondition(t, fx.conn, pmprovidersv1alpha1.ConnectionConditionValid, metav1.ConditionFalse, pmprovidersv1alpha1.ConnectionInvalidURLReason)
		})
	}
}

func TestValidateReconcilerDoesNothingOnDeletion(t *testing.T) {
	fx := newFixture(t, "http://not-https.example")
	fx.conn.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	res, err := (&validateReconciler{}).reconcile(context.Background(), nil, fx.conn)
	require.NoError(t, err)

	assert.Equal(t, result{}, res)
	assert.Empty(t, fx.conn.Status.Conditions)
}
