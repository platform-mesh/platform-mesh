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

package remoteproviders

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"
	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/remote-providers-agent-server/pkg/server"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// testHandlerDeliversKubeconfig: an end-to-end /v1/connect handshake
// against a real Tenant minted by the Tenant controller. The handler
// verifies the JWT against the Tenant's HMAC, creates a TenantConnection
// CR, writes the kubeconfig Secret, and marks the TenantConnection Active.
func testHandlerDeliversKubeconfig(t *testing.T, e *env) {
	ctx := t.Context()
	const tenantName = "test-handler-tenant"

	// 1. Mint a Tenant + wait for its registration-token Secret.
	require.NoError(t, e.cl.Create(ctx, &remotev1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: tenantName, Namespace: testNamespace},
	}))

	var tokenID string
	var hmacSecret []byte
	wait.Until(t, func() bool {
		sec := &corev1.Secret{}
		if err := e.cl.Get(ctx, types.NamespacedName{Name: tenantName + "-registration-token", Namespace: testNamespace}, sec); err != nil {
			return false
		}
		raw, ok := sec.Data[remotev1alpha1.RegistrationTokenSecretKey]
		if !ok || len(raw) == 0 {
			return false
		}
		tok, err := agentclient.ParseToken(string(raw))
		if err != nil {
			return false
		}
		tokenID = tok.TokenID
		hmacSecret = tok.Secret
		return tokenID != ""
	}, defaultTestTimeout, defaultTickInterval, "registration-token Secret should be minted")

	// 2. Serve the handler on a local httptest server backed by the
	// same workspace client the controllers use.
	srv := httptest.NewServer(&server.Handler{
		Client:      e.cl,
		Scheme:      e.cl.Scheme(),
		ReplayCache: agentclient.NewReplayCache(0),
	})
	t.Cleanup(srv.Close)

	// 3. Build + sign a handshake body, then POST it.
	body, err := json.Marshal(agentclientv1.HandshakeRequest{
		KcpURL:      "https://pm.example.test:6443/clusters/root:provider",
		KcpCABundle: "-----BEGIN CERTIFICATE-----\nMIIBdummy\n-----END CERTIFICATE-----\n",
		SAToken:     "dummy-sa-token",
	})
	require.NoError(t, err)

	jwt, err := agentclient.SignCallCredential(hmacSecret, tokenID, body, 60*time.Second)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/connect", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+jwt)

	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	require.Equalf(t, http.StatusOK, resp.StatusCode, "handshake failed: %s", string(respBody))

	// 4. Exactly one TenantConnection with the expected labels and owner exists.
	var tenantConns remotev1alpha1.TenantConnectionList
	require.NoError(t, e.cl.List(ctx, &tenantConns,
		ctrlruntimeclient.InNamespace(testNamespace),
		ctrlruntimeclient.MatchingLabels{server.TenantLabelKey: tenantName}))
	require.Len(t, tenantConns.Items, 1)
	tenantConn := tenantConns.Items[0]
	assert.Equal(t, tenantName, tenantConn.Spec.TenantRef.Name)
	require.NotNil(t, tenantConn.Spec.KubeconfigSecretRef)
	assert.Equal(t, tenantConn.Name+"-kubeconfig", tenantConn.Spec.KubeconfigSecretRef.Name)

	// Owner reference back to the Tenant.
	ownedBy := false
	for _, ref := range tenantConn.OwnerReferences {
		if ref.Kind == "Tenant" && ref.Name == tenantName {
			ownedBy = true
			break
		}
	}
	assert.True(t, ownedBy, "TenantConnection should be owned by its Tenant")

	// markTenantConnectionActive ran.
	assert.Equal(t, remotev1alpha1.TenantConnectionPhaseActive, tenantConn.Status.Phase)
	assert.NotNil(t, tenantConn.Status.LastRefreshed)

	// 5. Kubeconfig Secret carries the handshake payload.
	kcSec := &corev1.Secret{}
	require.NoError(t, e.cl.Get(ctx, types.NamespacedName{Name: tenantConn.Spec.KubeconfigSecretRef.Name, Namespace: testNamespace}, kcSec))
	assert.Equal(t, "true", kcSec.Labels[server.KubeconfigLabelKey])
	assert.Contains(t, string(kcSec.Data["kubeconfig"]), "dummy-sa-token")
}
