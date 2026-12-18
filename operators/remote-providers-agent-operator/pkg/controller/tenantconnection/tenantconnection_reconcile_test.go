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

package tenantconnection

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// Shared by the tests of the reconcilers, see tenantconnection_reconcile_<step>_test.go.

const (
	testNamespace        = "agent-system"
	testTenant           = "t1"
	testTenantConnection = testTenant + "-abc"
	testSecret           = testTenantConnection + "-kubeconfig"
	testSANamespace      = "default"
	testSAName           = "sa1"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(remotev1alpha1.AddToScheme(s))
	return s
}

func newFakeClient(t *testing.T, objs ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{corev1.SchemeGroupVersion, remotev1alpha1.SchemeGroupVersion})
	mapper.Add(corev1.SchemeGroupVersion.WithKind("Secret"), meta.RESTScopeNamespace)
	mapper.Add(remotev1alpha1.SchemeGroupVersion.WithKind("Tenant"), meta.RESTScopeRoot)
	mapper.Add(remotev1alpha1.SchemeGroupVersion.WithKind("TenantConnection"), meta.RESTScopeRoot)
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithRESTMapper(mapper).WithObjects(objs...).Build()
}

func newTenantConnection() *remotev1alpha1.TenantConnection {
	return &remotev1alpha1.TenantConnection{
		ObjectMeta: metav1.ObjectMeta{
			Name:       testTenantConnection,
			UID:        "tc-uid",
			Finalizers: []string{Finalizer},
		},
	}
}

func markDeleted(obj metav1.Object) {
	obj.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
}

// newKubeconfigSecret returns a kubeconfig Secret, as the remote providers agent
// server writes it, whose kubeconfig carries token.
func newKubeconfigSecret(t *testing.T, token string) *corev1.Secret {
	t.Helper()
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      testSecret,
			Namespace: testNamespace,
			UID:       "secret-uid",
			Labels: map[string]string{
				remotev1alpha1.KubeconfigLabelKey:       "true",
				remotev1alpha1.TenantLabelKey:           testTenant,
				remotev1alpha1.TenantConnectionLabelKey: testTenantConnection,
			},
		},
		Data: map[string][]byte{"kubeconfig": kubeconfigWithToken(t, token)},
	}
}

func kubeconfigWithToken(t *testing.T, token string) []byte {
	t.Helper()
	cfg := clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"kcp": {Server: "https://kcp.example.com/clusters/c1"}},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"sa": {Token: token}},
		Contexts:       map[string]*clientcmdapi.Context{"default": {Cluster: "kcp", AuthInfo: "sa"}},
		CurrentContext: "default",
	}
	raw, err := clientcmd.Write(cfg)
	require.NoError(t, err)
	return raw
}

// tokenInSecret returns the token of the kubeconfig in secret.
func tokenInSecret(t *testing.T, secret *corev1.Secret) string {
	t.Helper()
	cfg, err := loadKubeconfig(secret)
	require.NoError(t, err)
	token, err := currentTokenFromKubeconfig(cfg)
	require.NoError(t, err)
	return token
}

// saJWT returns an unsigned JWT for the ServiceAccount namespace/name, like the
// ones kcp's TokenRequest returns. A zero exp leaves out the exp claim.
func saJWT(t *testing.T, namespace, name string, exp time.Time) string {
	t.Helper()
	return saJWTIssuedAt(t, namespace, name, time.Time{}, exp)
}

// saJWTIssuedAt is saJWT with an iat claim; a zero iat leaves it out.
func saJWTIssuedAt(t *testing.T, namespace, name string, iat, exp time.Time) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	require.NoError(t, err)
	claims := map[string]any{"sub": "system:serviceaccount:" + namespace + ":" + name}
	if !iat.IsZero() {
		claims["iat"] = iat.Unix()
	}
	if !exp.IsZero() {
		claims["exp"] = exp.Unix()
	}
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	enc := base64.RawURLEncoding.EncodeToString
	return enc(header) + "." + enc(payload) + "."
}
