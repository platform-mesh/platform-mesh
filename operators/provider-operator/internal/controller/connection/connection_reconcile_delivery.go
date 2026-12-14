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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/provider-operator/pkg/config"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
)

// kubeRootCAConfigMap is the ConfigMap kcp publishes its root CA in, in
// every namespace.
const kubeRootCAConfigMap = "kube-root-ca.crt"

// deliveryReconciler delivers the kubeconfig to the remote providers agent
// server: it picks the protocol version, builds the kubeconfig and PUTs it,
// keyed by the Connection's UID, and sets KubeconfigDelivered. On success it
// requeues after resyncInterval: the next PUT repairs a remote copy that has
// lapsed or gone missing in the meantime.
//
// On deletion, while the Connection still has the finalizer, it sends one
// DELETE and goes on whatever the outcome: an unreachable provider must not
// block deleting a Connection. If the DELETE
// fails, the provider keeps the kubeconfig. Its token stops working when the
// Connection's token Secret is deleted with it, unless the provider has already
// renewed it.
type deliveryReconciler struct {
	httpClient      *http.Client
	versions        *versionCache
	kcpExternalURL  string
	kcpCABundlePath string
	// apiReader returns an uncached reader for the cluster in ctx. kcp's root
	// CA is read through it, so ConfigMaps need no list or watch.
	apiReader func(ctx context.Context) (ctrlruntimeclient.Reader, error)
}

// apiReaderFromContext returns the API reader of the cluster in ctx.
func apiReaderFromContext(mgr mcmanager.Manager) func(ctx context.Context) (ctrlruntimeclient.Reader, error) {
	return func(ctx context.Context) (ctrlruntimeclient.Reader, error) {
		cl, err := mgr.ClusterFromContext(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve cluster from context: %w", err)
		}
		return cl.GetAPIReader(), nil
	}
}

func (r *deliveryReconciler) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (result, error) {
	if !conn.DeletionTimestamp.IsZero() {
		if controllerutil.ContainsFinalizer(conn, finalizer) {
			r.deleteRemote(ctx, cl, conn)
		}
		return result{}, nil
	}

	// The validate and SA-token steps have checked both, so a problem here
	// means they changed in between; the next reconciliation reports it.
	token, reason, message, err := registrationToken(ctx, cl, conn)
	if err != nil {
		return result{}, err
	}
	if reason != "" {
		return result{}, fmt.Errorf("registration token is not usable: %s", message)
	}
	saToken, err := serviceAccountToken(ctx, cl, conn)
	if err != nil {
		return result{}, err
	}
	if saToken == "" {
		return result{}, fmt.Errorf("SA-token Secret %s/%s has no token", conn.Namespace, saTokenSecretName(conn))
	}

	version, res, ok := r.version(ctx, conn)
	if !ok {
		return res, nil
	}

	reader, err := r.apiReader(ctx)
	if err != nil {
		return result{}, err
	}
	caBundle, err := r.kcpCABundle(ctx, reader, conn.Namespace)
	if err != nil {
		return result{}, fmt.Errorf("read kcp CA bundle: %w", err)
	}
	if len(caBundle) == 0 {
		setKubeconfigDelivered(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionKCPCAPendingReason,
			fmt.Sprintf("waiting for kcp to publish its CA in ConfigMap %s/%s", conn.Namespace, kubeRootCAConfigMap))
		return result{requeueAfter: retryOther}, nil
	}

	// The kubeconfig points at the kcp logical cluster, not at the
	// multi-provider's prefixed cluster name.
	clusterName, _ := mccontext.ClusterFrom(ctx)
	kcpURL, err := url.JoinPath(r.kcpExternalURL, "clusters", config.LogicalClusterName(clusterName))
	if err != nil {
		return result{}, fmt.Errorf("build kcp workspace URL: %w", err)
	}
	body := agentclientv1.HandshakeRequest{
		KcpURL:      kcpURL,
		KcpCABundle: string(caBundle),
		SAToken:     saToken,
	}

	log := logger.LoadLoggerFromContext(ctx)
	requestID := newRequestID()
	switch version {
	case agentclient.V1:
		err = agentclientv1.PutConnection(ctx, r.httpClient, conn.Spec.URL, string(conn.UID), token, body, requestID)
	default:
		return result{}, fmt.Errorf("negotiated protocol version %q has no client", version)
	}
	if err == nil {
		// Keep the message stable: a status change per resync would
		// only churn the object.
		setKubeconfigDelivered(conn, metav1.ConditionTrue,
			pmprovidersv1alpha1.ConnectionHandshakeSucceededReason,
			"kubeconfig delivered")
		log.Info().Str("url", conn.Spec.URL).Str("requestID", requestID).Msg("kubeconfig delivered")
		return result{requeueAfter: resyncInterval}, nil
	}

	reason, msg, retry := r.describeFailure(conn.Spec.URL, requestID, err)
	log.Info().Err(err).Str("url", conn.Spec.URL).Str("requestID", requestID).Str("reason", reason).Msg("kubeconfig delivery failed")
	setKubeconfigDelivered(conn, metav1.ConditionFalse, reason, msg)
	return result{requeueAfter: retry}, nil
}

// deleteRemote sends one DELETE for the Connection, and logs when it fails.
func (r *deliveryReconciler) deleteRemote(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("url", conn.Spec.URL)
	const leftToProvider = "could not remove the delivered kubeconfig on the remote side, leaving it to the provider"

	token, reason, message, err := registrationToken(ctx, cl, conn)
	if err != nil {
		log.Info().Err(err).Msg(leftToProvider)
		return
	}
	if reason != "" {
		log.Info().Str("reason", message).Msg(leftToProvider)
		return
	}
	version, _, ok := r.version(ctx, conn)
	if !ok {
		log.Info().Msg(leftToProvider + ": no protocol version")
		return
	}

	requestID := newRequestID()
	switch version {
	case agentclient.V1:
		err = agentclientv1.DeleteConnection(ctx, r.httpClient, conn.Spec.URL, string(conn.UID), token, requestID)
	default:
		err = fmt.Errorf("negotiated protocol version %q has no client", version)
	}
	if err != nil {
		log.Info().Err(err).Str("requestID", requestID).Msg(leftToProvider)
		return
	}
	log.Info().Str("requestID", requestID).Msg("removed delivered kubeconfig")
}

// version returns the protocol version for the Connection's server, reading
// /versions when it is not cached. When there is none, it sets
// KubeconfigDelivered and returns ok=false with the retry.
func (r *deliveryReconciler) version(ctx context.Context, conn *pmprovidersv1alpha1.Connection) (version string, res result, ok bool) {
	if cached, hit := r.versions.get(conn.Spec.URL); hit {
		return cached, result{}, true
	}
	picked, serverVersions, err := negotiateVersion(ctx, r.httpClient, conn.Spec.URL)
	if err != nil {
		logger.LoadLoggerFromContext(ctx).Info().Err(err).Str("url", conn.Spec.URL).Msg("version probe failed")
		setKubeconfigDelivered(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("probe %s/versions: %v", conn.Spec.URL, dialErrorForStatus(err)))
		return "", result{requeueAfter: retryUnreachable}, false
	}
	if picked == "" {
		setKubeconfigDelivered(conn, metav1.ConditionFalse,
			pmprovidersv1alpha1.ConnectionUnsupportedProtocolVersionReason,
			fmt.Sprintf("no mutually supported protocol version: provider offers %v, operator supports %v",
				serverVersions, agentclient.SupportedVersions))
		return "", result{requeueAfter: retryRejected}, false
	}
	r.versions.set(conn.Spec.URL, picked)
	return picked, result{}, true
}

// kcpCABundle returns the CA bundle for the delivered kubeconfig: the file at
// kcpCABundlePath if set, else kcp's root CA from namespace. It returns nothing
// while kcp has not published its root CA.
func (r *deliveryReconciler) kcpCABundle(ctx context.Context, reader ctrlruntimeclient.Reader, namespace string) ([]byte, error) {
	if r.kcpCABundlePath != "" {
		return os.ReadFile(r.kcpCABundlePath)
	}
	rootCA := &corev1.ConfigMap{}
	if err := reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: kubeRootCAConfigMap}, rootCA); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get ConfigMap %s/%s: %w", namespace, kubeRootCAConfigMap, err)
	}
	return []byte(rootCA.Data["ca.crt"]), nil
}

// describeFailure maps a failed PUT to a KubeconfigDelivered reason, a message
// the user can act on or quote to the provider, and a retry delay. When the
// server cannot be reached, or something else answered, the cached version is
// dropped, so a version the provider no longer serves is read again.
func (r *deliveryReconciler) describeFailure(baseURL, requestID string, err error) (reason, msg string, retry time.Duration) {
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
		r.versions.invalidate(baseURL)
		return pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("%s returned HTTP %d without a remote providers agent response; "+
				"the agent server may be down or not exposed at this URL (request-id %s)",
				baseURL, unexpected.StatusCode, requestID), retryUnreachable
	default:
		r.versions.invalidate(baseURL)
		return pmprovidersv1alpha1.ConnectionServerUnreachableReason,
			fmt.Sprintf("could not reach %s: %v (request-id %s)", baseURL, dialErrorForStatus(err), requestID), retryUnreachable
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

// versionCache remembers the protocol version picked for each server URL. It
// is safe for concurrent use.
type versionCache struct {
	mu    sync.Mutex
	store map[string]string
}

func newVersionCache() *versionCache {
	return &versionCache{store: map[string]string{}}
}

func (c *versionCache) get(baseURL string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	version, ok := c.store[baseURL]
	return version, ok
}

func (c *versionCache) set(baseURL, version string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store[baseURL] = version
}

// invalidate forgets the version for baseURL, so the next delivery reads
// /versions again.
func (c *versionCache) invalidate(baseURL string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.store, baseURL)
}

// negotiateVersion reads <baseURL>/versions and returns the newest version
// both sides support, or "" if there is none, together with the server's list
// for the status message.
func negotiateVersion(ctx context.Context, cl *http.Client, baseURL string) (picked string, serverVersions []string, err error) {
	probeURL, err := url.JoinPath(baseURL, agentclient.VersionsPath)
	if err != nil {
		return "", nil, fmt.Errorf("build /versions URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("build /versions request: %w", err)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("GET %s: %w", probeURL, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		// Not the body: this ends up in the Connection's status.
		return "", nil, fmt.Errorf("GET %s: HTTP %d", probeURL, resp.StatusCode)
	}
	var payload agentclient.VersionsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		return "", nil, fmt.Errorf("decode /versions response: %w", err)
	}
	// Operator preference order is agentclient.SupportedVersions
	// (newest first). Pick the first one the server also offers.
	serverSet := make(map[string]struct{}, len(payload.Versions))
	for _, v := range payload.Versions {
		serverSet[v] = struct{}{}
	}
	for _, v := range agentclient.SupportedVersions {
		if _, ok := serverSet[v]; ok {
			return v, payload.Versions, nil
		}
	}
	return "", payload.Versions, nil
}
