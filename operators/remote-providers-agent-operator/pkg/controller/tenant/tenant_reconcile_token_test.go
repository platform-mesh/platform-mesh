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

package tenant

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testNamespace = "agent-system"
	testTenant    = "t1"
)

func testScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(remotev1alpha1.AddToScheme(s))
	return s
}

func newTokenReconciler(objs ...ctrlruntimeclient.Object) (*tokenReconciler, ctrlruntimeclient.Client) {
	mapper := apimeta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion, remotev1alpha1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), apimeta.RESTScopeNamespace)
	mapper.Add(remotev1alpha1.SchemeGroupVersion.WithKind("Tenant"), apimeta.RESTScopeRoot)
	s := testScheme()
	cl := fake.NewClientBuilder().WithScheme(s).WithRESTMapper(mapper).WithObjects(objs...).Build()
	return &tokenReconciler{client: cl, scheme: s, namespace: testNamespace}, cl
}

func newTenant() *remotev1alpha1.Tenant {
	return &remotev1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Name: testTenant, UID: "tenant-uid"}}
}

// newTokenSecret returns a registration token Secret as mint writes it for
// newTenant, with the token-id label set to labelID.
func newTokenSecret(tok agentclient.Token, labelID string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      remotev1alpha1.RegistrationTokenSecretName(testTenant),
			Namespace: testNamespace,
			Labels:    map[string]string{remotev1alpha1.TokenIDLabelKey: labelID},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: remotev1alpha1.SchemeGroupVersion.String(),
				Kind:       "Tenant",
				Name:       testTenant,
				UID:        "tenant-uid",
				Controller: ptr.To(true),
			}},
		},
		Data: map[string][]byte{remotev1alpha1.RegistrationTokenSecretKey: []byte(tok.String())},
	}
}

var testToken = agentclient.Token{TokenID: "id-x", Secret: []byte("hmac-key-material-32-bytes------")}

func readyCondition(t *testing.T, tenant *remotev1alpha1.Tenant) *metav1.Condition {
	t.Helper()
	cond := apimeta.FindStatusCondition(tenant.Status.Conditions, remotev1alpha1.TenantReady)
	require.NotNil(t, cond)
	return cond
}

func TestTokenReconcilerMintsMissingSecret(t *testing.T) {
	tenant := newTenant()
	r, cl := newTokenReconciler(tenant)

	res, err := r.reconcile(t.Context(), tenant)
	require.NoError(t, err)
	assert.Equal(t, result{}, res)

	secret := &corev1.Secret{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: remotev1alpha1.RegistrationTokenSecretName(testTenant), Namespace: testNamespace}, secret))
	tokenID, err := tokenIDFromSecret(secret)
	require.NoError(t, err, "a minted Secret must be usable")
	owner := metav1.GetControllerOf(secret)
	require.NotNil(t, owner)
	assert.Equal(t, tenant.UID, owner.UID)

	assert.Equal(t, tokenID, tenant.Status.TokenID)
	assert.Equal(t, &corev1.SecretReference{Name: secret.Name, Namespace: testNamespace}, tenant.Status.RegistrationTokenSecretRef)
	assert.Equal(t, metav1.ConditionTrue, readyCondition(t, tenant).Status)
}

func TestTokenReconcilerUsableSecretIsReady(t *testing.T) {
	tenant := newTenant()
	r, _ := newTokenReconciler(tenant, newTokenSecret(testToken, testToken.TokenID))

	_, err := r.reconcile(t.Context(), tenant)
	require.NoError(t, err)

	assert.Equal(t, testToken.TokenID, tenant.Status.TokenID)
	assert.Equal(t, metav1.ConditionTrue, readyCondition(t, tenant).Status)
}

// A Secret repaired with the same token ID makes the Tenant Ready again.
func TestTokenReconcilerRepairedSecretIsReadyAgain(t *testing.T) {
	tenant := newTenant()
	tenant.Status.TokenID = testToken.TokenID
	setTenantReady(tenant, metav1.ConditionFalse, remotev1alpha1.TenantNotReadyAwaitingSecretReason, "label is missing")
	r, _ := newTokenReconciler(tenant, newTokenSecret(testToken, testToken.TokenID))

	_, err := r.reconcile(t.Context(), tenant)
	require.NoError(t, err)

	cond := readyCondition(t, tenant)
	assert.Equal(t, metav1.ConditionTrue, cond.Status)
	assert.Equal(t, remotev1alpha1.TenantReadyReason, cond.Reason)
}

func TestTokenReconcilerUnusableSecretIsNotReady(t *testing.T) {
	tests := []struct {
		name   string
		secret *corev1.Secret
	}{
		{name: "label missing", secret: newTokenSecret(testToken, "")},
		{name: "label and token disagree", secret: newTokenSecret(testToken, "id-other")},
		{
			name: "token missing",
			secret: func() *corev1.Secret {
				s := newTokenSecret(testToken, testToken.TokenID)
				s.Data = nil
				return s
			}(),
		},
		{
			name: "token does not parse",
			secret: func() *corev1.Secret {
				s := newTokenSecret(testToken, testToken.TokenID)
				s.Data[remotev1alpha1.RegistrationTokenSecretKey] = []byte("garbage")
				return s
			}(),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tenant := newTenant()
			tenant.Status.TokenID = "id-before"
			r, _ := newTokenReconciler(tenant, tc.secret)

			_, err := r.reconcile(t.Context(), tenant)
			require.NoError(t, err)

			cond := readyCondition(t, tenant)
			assert.Equal(t, metav1.ConditionFalse, cond.Status)
			assert.Equal(t, remotev1alpha1.TenantNotReadyAwaitingSecretReason, cond.Reason)
			assert.Equal(t, "id-before", tenant.Status.TokenID, "status.tokenID must not change")
		})
	}
}

func TestTokenReconcilerWaitsForSecretOfDeletedTenant(t *testing.T) {
	tenant := newTenant()
	tenant.Status.TokenID = "id-before"
	stale := newTokenSecret(testToken, testToken.TokenID)
	stale.OwnerReferences[0].UID = "old-tenant-uid"
	r, cl := newTokenReconciler(tenant, stale)

	_, err := r.reconcile(t.Context(), tenant)
	require.NoError(t, err)

	secret := &corev1.Secret{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(stale), secret))
	assert.Equal(t, stale.OwnerReferences, secret.OwnerReferences, "the Secret is left alone")

	cond := readyCondition(t, tenant)
	assert.Equal(t, metav1.ConditionFalse, cond.Status)
	assert.Equal(t, remotev1alpha1.TenantNotReadyAwaitingSecretReason, cond.Reason)
	assert.Contains(t, cond.Message, "left over from a deleted Tenant")
	assert.Equal(t, "id-before", tenant.Status.TokenID, "status.tokenID must not change")
}

func TestTokenReconcilerAdoptsOrphanedSecret(t *testing.T) {
	tenant := newTenant()
	orphan := newTokenSecret(testToken, testToken.TokenID)
	orphan.OwnerReferences = nil
	r, cl := newTokenReconciler(tenant, orphan)

	_, err := r.reconcile(t.Context(), tenant)
	require.NoError(t, err)

	secret := &corev1.Secret{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(orphan), secret))
	owner := metav1.GetControllerOf(secret)
	require.NotNil(t, owner)
	assert.Equal(t, tenant.UID, owner.UID)
	assert.Equal(t, orphan.Data, secret.Data, "the token is kept")

	assert.Equal(t, testToken.TokenID, tenant.Status.TokenID)
	assert.Equal(t, metav1.ConditionTrue, readyCondition(t, tenant).Status)
}

func TestTokenReconcilerDeletionDoesNothing(t *testing.T) {
	tenant := newTenant()
	tenant.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	tenant.Finalizers = []string{"test/hold"}
	r, cl := newTokenReconciler(tenant)

	_, err := r.reconcile(t.Context(), tenant)
	require.NoError(t, err)

	var secrets corev1.SecretList
	require.NoError(t, cl.List(t.Context(), &secrets))
	assert.Empty(t, secrets.Items, "no Secret is minted for a Tenant being deleted")
	assert.Empty(t, tenant.Status.Conditions)
}
