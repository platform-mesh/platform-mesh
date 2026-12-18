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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"
	"go.platform-mesh.io/remote-providers-agent-server/pkg/server"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// testHandlerDeliversKubeconfig: an end-to-end PUT/DELETE on
// /v1/connections/{connectionID} against a real Tenant minted by the
// Tenant controller. The handler verifies the JWT against the Tenant's
// HMAC and writes (or deletes) only the kubeconfig Secret; the
// TenantConnection controller creates the TenantConnection from it and
// removes it again once the Secret is gone.
func testHandlerDeliversKubeconfig(t *testing.T, e *env) {
	ctx := t.Context()
	const (
		tenantName   = "test-handler-tenant"
		connectionID = "8c6b1a1e-4d2f-4c55-9a43-0f2f6b1e7c11"
	)

	// 1. Mint a Tenant + wait for its registration-token Secret.
	require.NoError(t, e.cl.Create(ctx, &remotev1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: tenantName},
	}))

	var tokenID string
	var hmacSecret []byte
	wait.Until(t, func() bool {
		sec := &corev1.Secret{}
		if err := e.cl.Get(ctx, types.NamespacedName{Name: remotev1alpha1.RegistrationTokenSecretName(tenantName), Namespace: testNamespace}, sec); err != nil {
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
	// controllers' manager client, which indexes Tenants by tokenID,
	// mounted like cmd does.
	pattern := agentclient.ConnectionsPath(agentclient.V1) + "{" + server.ConnectionIDPathValue + "}"
	mux := http.NewServeMux()
	h := &server.Handler{
		Client:    e.mgrCl,
		Scheme:    e.mgrCl.Scheme(),
		Namespace: testNamespace,
	}
	mux.Handle(http.MethodPut+" "+pattern, h)
	mux.Handle(http.MethodDelete+" "+pattern, h)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	send := func(method string, body []byte) {
		t.Helper()
		path := agentclient.ConnectionPath(agentclient.V1, connectionID)
		jwt, err := agentclient.SignCallCredential(hmacSecret, tokenID, method, path, body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+jwt)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close() //nolint:errcheck
		respBody, _ := io.ReadAll(resp.Body)
		require.Equalf(t, http.StatusOK, resp.StatusCode, "%s failed: %s", method, string(respBody))
	}

	// 3. PUT a kubeconfig.
	body, err := json.Marshal(agentclientv1.HandshakeRequest{
		KcpURL:      "https://pm.example.test:6443/clusters/root:provider",
		KcpCABundle: "-----BEGIN CERTIFICATE-----\nMIIBdummy\n-----END CERTIFICATE-----\n",
		SAToken:     "dummy-sa-token",
	})
	require.NoError(t, err)
	send(http.MethodPut, body)

	// 4. Exactly one kubeconfig Secret, owned by the Tenant, carrying the payload.
	var secrets corev1.SecretList
	require.NoError(t, e.cl.List(ctx, &secrets,
		ctrlruntimeclient.InNamespace(testNamespace),
		ctrlruntimeclient.MatchingLabels{
			remotev1alpha1.KubeconfigLabelKey: "true",
			remotev1alpha1.TenantLabelKey:     tenantName,
		}))
	require.Len(t, secrets.Items, 1)
	kcSec := secrets.Items[0]
	tenantConnName := kcSec.Labels[remotev1alpha1.TenantConnectionLabelKey]
	require.NotEmpty(t, tenantConnName)
	owner := metav1.GetControllerOf(&kcSec)
	require.NotNil(t, owner)
	assert.Equal(t, "Tenant", owner.Kind)
	assert.Equal(t, tenantName, owner.Name)
	assert.Contains(t, string(kcSec.Data["kubeconfig"]), "dummy-sa-token")

	// 5. The TenantConnection controller creates the TenantConnection.
	tenantConn := &remotev1alpha1.TenantConnection{}
	wait.Until(t, func() bool {
		return e.cl.Get(ctx, types.NamespacedName{Name: tenantConnName}, tenantConn) == nil
	}, defaultTestTimeout, defaultTickInterval, "TenantConnection should be created from the kubeconfig Secret")
	assert.Equal(t, tenantName, tenantConn.Spec.TenantRef.Name)
	require.NotNil(t, tenantConn.Spec.KubeconfigSecretRef)
	assert.Equal(t, kcSec.Name, tenantConn.Spec.KubeconfigSecretRef.Name)
	assert.Equal(t, testNamespace, tenantConn.Spec.KubeconfigSecretRef.Namespace)
	ownedBy := false
	for _, ref := range tenantConn.OwnerReferences {
		if ref.Kind == "Tenant" && ref.Name == tenantName {
			ownedBy = true
			break
		}
	}
	assert.True(t, ownedBy, "TenantConnection should be owned by its Tenant")

	// 6. DELETE removes the Secret; the controller then removes the
	// TenantConnection.
	send(http.MethodDelete, nil)
	wait.Until(t, func() bool {
		err := e.cl.Get(ctx, types.NamespacedName{Name: tenantConnName}, &remotev1alpha1.TenantConnection{})
		return apierrors.IsNotFound(err)
	}, defaultTestTimeout, defaultTickInterval, "TenantConnection should be deleted after its Secret is gone")
}
