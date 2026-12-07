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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
)

// handshakeReconciler builds the HandshakeRequest body, signs the JWT
// call credential, and POSTs /connect at the negotiated version.
//
// invalidateVer is called on dial failure so a stale cached version
// (e.g. one the provider dropped after a server upgrade) is re-probed
// on the next retry.
type handshakeReconciler struct {
	kcpExternalURL string
	readCABundle   func() ([]byte, error)
	invalidateVer  func(baseURL string)
}

// reconcile maps the POST response to the KubeconfigDelivered condition:
// 200 → True/HandshakeSucceeded, any other status or a dial error →
// False/ServerUnreachable.
func (h *handshakeReconciler) reconcile(
	ctx context.Context,
	httpClient *http.Client,
	conn *pmprovidersv1alpha1.Connection,
	clusterName string,
	version string,
	parsedRegistrationToken agentclient.Token,
	saToken string,
) (ctrl.Result, error) {
	log := logger.LoadLoggerFromContext(ctx)
	caBundle, err := h.readCABundle()
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("read kcp CA bundle: %w", err)
	}

	kcpURL, err := url.JoinPath(h.kcpExternalURL, "clusters", clusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("build kcp workspace URL: %w", err)
	}
	body := agentclientv1.HandshakeRequest{
		ConnectionID: string(conn.UID),
		KcpURL:      kcpURL,
		KcpCABundle: string(caBundle),
		SAToken:     saToken,
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("marshal /connect body: %w", err)
	}

	jwt, err := agentclient.SignCallCredential(parsedRegistrationToken.Secret, parsedRegistrationToken.TokenID, bodyBytes, 0)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("sign JWT call credential: %w", err)
	}

	connectURL, err := url.JoinPath(conn.Spec.URL, agentclient.ConnectPath(version))
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("build /connect URL: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, connectURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("build /connect request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+jwt)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(httpReq)
	if err != nil {
		log.Info().Err(err).Str("url", connectURL).Msg("/connect dial failed")
		h.invalidateVer(conn.Spec.URL)
		setKubeconfigDelivered(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("dial %s: %v", connectURL, err))
		return ctrl.Result{RequeueAfter: retryUnreachable}, nil
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	switch resp.StatusCode {
	case http.StatusOK:
		setKubeconfigDelivered(conn, metav1.ConditionTrue,
			pmprovidersv1alpha1.ConnectionHandshakeSucceededReason,
			"handshake completed")
		log.Info().Str("url", connectURL).Msg("handshake succeeded")
		return ctrl.Result{}, nil
	default:
		setKubeconfigDelivered(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("unexpected %d from /connect: %s", resp.StatusCode, trim(string(respBody))))
		return ctrl.Result{RequeueAfter: retryOther}, nil
	}
}
