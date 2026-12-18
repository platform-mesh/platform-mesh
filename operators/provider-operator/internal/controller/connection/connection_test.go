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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// newTestScheme returns a scheme with corev1 and providers/v1alpha1, for the
// fake client.
func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	sch := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(sch))
	require.NoError(t, pmprovidersv1alpha1.AddToScheme(sch))
	return sch
}

// testFixture bundles the inputs to the reconcile chain so tests can
// mutate one field (e.g. tweak Spec.URL) without rebuilding the
// Connection and registration token Secret from scratch.
type testFixture struct {
	token          agentclient.Token
	conn           *pmprovidersv1alpha1.Connection
	secret         *corev1.Secret
	serviceAccount *corev1.ServiceAccount
	// saTokenSecret is the Connection's SA-token Secret, with the token
	// "stub-sa-token".
	saTokenSecret *corev1.Secret
}

func newFixture(t *testing.T, serverURL string) testFixture {
	t.Helper()
	tok := agentclient.Token{
		TokenID: "id-xyz",
		Secret:  []byte("hmac-secret-material"),
	}
	raw := tok.String()
	return testFixture{
		token: tok,
		conn: &pmprovidersv1alpha1.Connection{
			ObjectMeta: metav1.ObjectMeta{Name: "p-connection", Namespace: "default", UID: "p-connection-uid"},
			Spec: pmprovidersv1alpha1.ConnectionSpec{
				ServiceAccountRef: corev1.LocalObjectReference{Name: "p-provider"},
				URL:               serverURL,
				RegistrationTokenSecretRef: pmprovidersv1alpha1.RegistrationTokenSecretRef{
					Name: "p-registration-token",
					Key:  "registrationToken",
				},
			},
		},
		secret: &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "p-registration-token", Namespace: "default"},
			Data:       map[string][]byte{"registrationToken": []byte(raw)},
		},
		serviceAccount: &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: "p-provider", Namespace: "default"},
		},
		saTokenSecret: &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "connection-p-connection-uid-token", Namespace: "default"},
			Type:       corev1.SecretTypeServiceAccountToken,
			Data:       map[string][]byte{corev1.ServiceAccountTokenKey: []byte("stub-sa-token")},
		},
	}
}

// newFakeClient returns a fake client holding objs, with the Connection status
// subresource.
func newFakeClient(t *testing.T, objs ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	t.Helper()
	return fake.NewClientBuilder().
		WithScheme(newTestScheme(t)).
		WithStatusSubresource(&pmprovidersv1alpha1.Connection{}).
		WithObjects(objs...).
		Build()
}

// testCtx returns a context with a fresh logger attached, matching
// what the top-level Reconcile sets up in production.
func testCtx(t *testing.T) context.Context {
	t.Helper()
	l, err := logger.New(logger.DefaultConfig())
	require.NoError(t, err)
	return logger.SetLoggerInContext(context.Background(), l)
}

// clusterCtx is testCtx in the cluster "test-cluster", as Reconcile sets it up.
func clusterCtx(t *testing.T) context.Context {
	t.Helper()
	return clusterCtxNamed(t, "test-cluster")
}

// clusterCtxNamed is testCtx in the multi-provider cluster name.
func clusterCtxNamed(t *testing.T, name multicluster.ClusterName) context.Context {
	t.Helper()
	return mccontext.WithCluster(testCtx(t), name)
}

// requireCondition checks the condition's status and reason, and returns it.
func requireCondition(t *testing.T, conn *pmprovidersv1alpha1.Connection, condType string, status metav1.ConditionStatus, reason string) *metav1.Condition {
	t.Helper()
	c := apimeta.FindStatusCondition(conn.Status.Conditions, condType)
	require.NotNil(t, c, "condition %s", condType)
	assert.Equal(t, status, c.Status, "condition %s: %s", condType, c.Message)
	assert.Equal(t, reason, c.Reason, "condition %s: %s", condType, c.Message)
	return c
}
