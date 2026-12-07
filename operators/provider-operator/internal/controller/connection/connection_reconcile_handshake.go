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
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
)

// handshakeReconciler builds the HandshakeRequest body and PUTs it to
// the remote providers agent server at the negotiated version, keyed by
// the Connection's UID.
//
// invalidateVer is called when the server cannot be reached, or
// something else answered, so a stale cached version (e.g. one the
// provider dropped after a server upgrade) is re-probed on the next
// retry.
type handshakeReconciler struct {
	kcpExternalURL string
	readCABundle   func() ([]byte, error)
	invalidateVer  func(baseURL string)
}

// reconcile maps the PUT outcome to the KubeconfigDelivered condition.
// On success it requeues after resyncInterval: the next PUT repairs a
// remote copy that has lapsed or gone missing in the meantime.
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
		KcpURL:      kcpURL,
		KcpCABundle: string(caBundle),
		SAToken:     saToken,
	}

	requestID := newRequestID()
	switch version {
	case agentclient.V1:
		err = agentclientv1.PutConnection(ctx, httpClient, conn.Spec.URL, string(conn.UID), parsedRegistrationToken, body, requestID)
	default:
		return ctrl.Result{}, fmt.Errorf("negotiated handshake version %q has no client", version)
	}
	if err == nil {
		// Keep the message stable: a status change per resync would
		// only churn the object.
		setKubeconfigDelivered(conn, metav1.ConditionTrue,
			pmprovidersv1alpha1.ConnectionHandshakeSucceededReason,
			"kubeconfig delivered")
		log.Info().Str("url", conn.Spec.URL).Str("requestID", requestID).Msg("kubeconfig delivered")
		return ctrl.Result{RequeueAfter: resyncInterval}, nil
	}

	reason, msg, retry := h.describeFailure(conn.Spec.URL, requestID, err)
	log.Info().Err(err).Str("url", conn.Spec.URL).Str("requestID", requestID).Str("reason", reason).Msg("kubeconfig delivery failed")
	setKubeconfigDelivered(conn, metav1.ConditionFalse, reason, msg)
	return ctrl.Result{RequeueAfter: retry}, nil
}

// describeFailure maps a failed PUT or DELETE to a KubeconfigDelivered
// reason, a message the user can act on or quote to the provider, and a
// retry delay.
func (h *handshakeReconciler) describeFailure(baseURL, requestID string, err error) (reason, msg string, retry time.Duration) {
	var agentErr *agentclientv1.Error
	var unexpected *agentclientv1.UnexpectedResponseError
	switch {
	case errors.As(err, &agentErr):
		reason, retry = pmprovidersv1alpha1.ConnectionHandshakeRejectedReason, retryOther
		if isTokenRejected(agentErr) {
			reason, retry = pmprovidersv1alpha1.ConnectionRegistrationTokenRejectedReason, retryRejected
		}
		return reason, fmt.Sprintf("%s rejected the request: %s: %s (request-id %s)",
			baseURL, agentErr.Reason, agentErr.Message, requestID), retry
	case errors.As(err, &unexpected):
		h.invalidateVer(baseURL)
		return pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("%s returned HTTP %d without a remote providers agent response; "+
				"the agent server may be down or not exposed at this URL (request-id %s)",
				baseURL, unexpected.StatusCode, requestID), retryUnreachable
	default:
		h.invalidateVer(baseURL)
		return pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("could not reach %s: %v (request-id %s)", baseURL, err, requestID), retryUnreachable
	}
}

// isTokenRejected reports whether the server refused the registration
// token itself; retrying with the same token cannot succeed.
func isTokenRejected(err *agentclientv1.Error) bool {
	return err.Reason == agentclientv1.ReasonUnknownToken || err.Reason == agentclientv1.ReasonInvalidCredential
}

// newRequestID returns a random ID for RequestIDHeader. PM generates it
// so it is known even when no response arrives.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
