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

package clusteraccess

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmgatewayv1alpha1 "go.platform-mesh.io/apis/gateway/v1alpha1"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/controllers/reconciler"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const listenerCA = "listener-ca"

func TestOwnCAFallback(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte(listenerCA), 0o600))

	inline := &rest.Config{Host: "https://kubernetes.default.svc", TLSClientConfig: rest.TLSClientConfig{CAData: []byte(listenerCA)}}
	fromFile := &rest.Config{Host: "https://kubernetes.default.svc", TLSClientConfig: rest.TLSClientConfig{CAFile: caFile}}

	tokenSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "token", Namespace: "ns"},
		Data:       map[string][]byte{"token": []byte("t")},
	}
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(tokenSecret).Build()

	clusterAccess := func(host string, insecure bool) pmgatewayv1alpha1.ClusterAccess {
		return pmgatewayv1alpha1.ClusterAccess{
			ObjectMeta: metav1.ObjectMeta{Name: "ca"},
			Spec: pmgatewayv1alpha1.ClusterAccessSpec{
				Host:                  host,
				InsecureSkipTLSVerify: insecure,
				Auth: &pmgatewayv1alpha1.AuthConfig{TokenSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{Name: "token", Namespace: "ns"}, Key: "token",
				}},
			},
		}
	}

	tests := []struct {
		name         string
		current      *rest.Config
		access       pmgatewayv1alpha1.ClusterAccess
		wantCA       string
		wantInsecure bool
	}{
		{name: "same server, inline CA", current: inline, access: clusterAccess("https://kubernetes.default.svc", false), wantCA: listenerCA},
		{name: "same server, CA file", current: fromFile, access: clusterAccess("https://kubernetes.default.svc:443", false), wantCA: listenerCA},
		{name: "remote server gets no listener CA", current: inline, access: clusterAccess("https://remote.example", false)},
		{name: "explicit opt-out is respected", current: inline, access: clusterAccess("https://kubernetes.default.svc", true), wantInsecure: true},
		{name: "no listener config", current: nil, access: clusterAccess("https://kubernetes.default.svc", false)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := buildTargetClusterConfig(t.Context(), tt.access, c, tt.current)
			require.NoError(t, err)
			assert.Equal(t, tt.wantCA, string(cfg.CAData), "listener config CAData")
			assert.Equal(t, tt.wantInsecure, cfg.Insecure, "listener config Insecure")

			schema, err := injectClusterMetadata(t.Context(), []byte(`{}`), tt.access, c, tt.current)
			require.NoError(t, err)
			md, err := reconciler.ExtractClusterMetadataFromSchema(schema)
			require.NoError(t, err)
			require.NotNil(t, md.InsecureSkipTLSVerify)
			assert.Equal(t, tt.wantInsecure, *md.InsecureSkipTLSVerify)
			if tt.wantCA == "" {
				assert.Nil(t, md.CA)
			} else {
				require.NotNil(t, md.CA)
				assert.Equal(t, base64.StdEncoding.EncodeToString([]byte(tt.wantCA)), md.CA.Data)
			}

			// What the gateway will build from that metadata.
			gw, err := pmgatewayv1alpha1.BuildRestConfigFromMetadata(*md)
			require.NoError(t, err)
			assert.Equal(t, tt.wantInsecure, gw.Insecure, "gateway Insecure")
			assert.Equal(t, tt.wantCA, string(gw.CAData), "gateway CAData")
		})
	}
}

// A host without a scheme must default to https, not client-go's http://.
func TestTargetConfigHostWithoutSchemeUsesHTTPS(t *testing.T) {
	tokenSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "token", Namespace: "ns"},
		Data:       map[string][]byte{"token": []byte("t")},
	}
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(tokenSecret).Build()
	access := pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{Name: "ca"},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host:              "remote.example:6443",
			IntrospectionPath: "/clusters/*",
			Auth: &pmgatewayv1alpha1.AuthConfig{TokenSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
				SecretReference: corev1.SecretReference{Name: "token", Namespace: "ns"}, Key: "token",
			}},
		},
	}

	cfg, err := buildTargetClusterConfig(t.Context(), access, c, nil)
	require.NoError(t, err)
	assert.Equal(t, "https://remote.example:6443/clusters/*", cfg.Host)
}
