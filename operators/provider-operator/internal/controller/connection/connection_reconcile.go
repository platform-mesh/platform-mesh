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
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/provider-operator/internal/config"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentclientv1 "go.platform-mesh.io/remote-providers-agent-server/client/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const (
	// Retry cadences for the different non-terminal non-happy paths.
	retryUnreachable  = 30 * time.Second
	retryRejected     = 60 * time.Second
	retry202          = 10 * time.Second
	retryOther        = 30 * time.Second
	retrySATokenEmpty = 2 * time.Second

	// resyncInterval is how often a delivered Connection is delivered
	// again. Deliveries are idempotent; a re-delivery repairs a remote
	// copy whose SA token lapsed (Revoked) or that was removed.
	resyncInterval = 30 * time.Minute

	// httpTimeout is the request timeout per delivery attempt.
	httpTimeout = 30 * time.Second

	// connectionFinalizer gives provider-operator one chance to ask the
	// remote providers agent server to remove what was delivered for a
	// Connection before it goes away. It never waits for that to succeed.
	connectionFinalizer = "providers.platform-mesh.io/connection"
)

// Reconciler drives the /connect handshake for a Connection.
type Reconciler struct {
	mgr        mcmanager.Manager
	httpClient *http.Client

	validate  *validateReconciler
	saToken   *saTokenReconciler
	version   *versionReconciler
	handshake *handshakeReconciler
}

// NewReconciler builds a Reconciler with production defaults. The
// options exposed via With* are for tests.
func NewReconciler(mgr mcmanager.Manager, cfg *config.ConnectionConfig) *Reconciler {
	verCache := newVersionCache()
	return &Reconciler{
		mgr:        mgr,
		httpClient: &http.Client{Timeout: httpTimeout},
		validate:   &validateReconciler{},
		saToken:    &saTokenReconciler{mintTokenForServiceAccount: defaultSATokenMinter},
		version:    &versionReconciler{verCache: verCache},
		handshake: &handshakeReconciler{
			kcpExternalURL: cfg.KCPExternalURL,
			readCABundle: func() ([]byte, error) {
				if cfg.KCPCABundlePath == "" {
					return nil, nil
				}
				return os.ReadFile(cfg.KCPCABundlePath)
			},
			invalidateVer: verCache.invalidate,
		},
	}
}

func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	ctx = mccontext.WithCluster(ctx, req.ClusterName)
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("controller", "Connection")
	ctx = logger.SetLoggerInContext(ctx, log)

	cluster, err := r.mgr.ClusterFromContext(ctx)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("resolve cluster from context: %w", err)
	}
	cl := cluster.GetClient()

	conn := &pmprovidersv1alpha1.Connection{}
	if err := cl.Get(ctx, req.NamespacedName, conn); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("get Connection: %w", err)
	}
	if !conn.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, cl, conn)
	}
	if controllerutil.AddFinalizer(conn, connectionFinalizer) {
		if err := cl.Update(ctx, conn); err != nil {
			if apierrors.IsConflict(err) {
				return ctrl.Result{Requeue: true}, nil
			}
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
	}

	// Every reconcile delivers: it is idempotent, and on success the
	// handshake phase requeues after resyncInterval. Status-only updates
	// do not trigger a reconcile (see SetupWithManager).

	// The handshake body carries the kcp logical cluster, not the
	// multi-provider's prefixed cluster name.
	result, dialErr := r.doReconcile(ctx, cl, conn, config.LogicalClusterName(req.ClusterName))
	conn.Status.ObservedGeneration = conn.Generation

	if err := cl.Status().Update(ctx, conn); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, fmt.Errorf("update Connection status: %w", err)
	}
	return result, dialErr
}

// doReconcile composes the phase reconcilers. Each phase mutates the
// Connection's status conditions in-place and may short-circuit the chain
// by returning done=true with a requeue cadence. Only the handshake
// phase returns the final Result directly.
func (r *Reconciler) doReconcile(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection, clusterName string) (ctrl.Result, error) {
	parsed, res, done, err := r.validate.reconcile(ctx, cl, conn)
	if done || err != nil {
		return res, err
	}

	saToken, res, done, err := r.saToken.reconcile(ctx, cl, conn)
	if done || err != nil {
		return res, err
	}

	httpClient, err := httpClientFor(r.httpClient, conn.Spec.CABundle)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("build HTTP client for /connect: %w", err)
	}

	version, res, done, err := r.version.reconcile(ctx, httpClient, conn)
	if done || err != nil {
		return res, err
	}

	return r.handshake.reconcile(ctx, httpClient, conn, clusterName, version, parsed, saToken)
}

// reconcileDelete makes one best-effort attempt to have the remote
// providers agent server remove what was delivered for the Connection,
// then releases the finalizer whatever the outcome. Neither side relies
// on the other for cleanup: an unreachable provider must not block
// deleting a Connection, and the provider side removes connections that
// are no longer delivered on its own.
func (r *Reconciler) reconcileDelete(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(conn, connectionFinalizer) {
		return ctrl.Result{}, nil
	}
	log := logger.LoadLoggerFromContext(ctx)
	if err := r.deleteRemote(ctx, cl, conn); err != nil {
		log.Info().Err(err).Str("url", conn.Spec.URL).Msg("could not remove the delivered kubeconfig on the remote side, leaving it to the provider")
	}

	controllerutil.RemoveFinalizer(conn, connectionFinalizer)
	if err := cl.Update(ctx, conn); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	return ctrl.Result{}, nil
}

// deleteRemote sends a single DELETE for the Connection.
func (r *Reconciler) deleteRemote(ctx context.Context, cl ctrlruntimeclient.Client, conn *pmprovidersv1alpha1.Connection) error {
	token, _, done, err := r.validate.reconcile(ctx, cl, conn)
	if err != nil {
		return err
	}
	if done {
		return errors.New("no usable registration token")
	}
	httpClient, err := httpClientFor(r.httpClient, conn.Spec.CABundle)
	if err != nil {
		return err
	}
	version, _, done, err := r.version.reconcile(ctx, httpClient, conn)
	if err != nil {
		return err
	}
	if done {
		// The version phase put the details on the condition.
		if c := apimeta.FindStatusCondition(conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered); c != nil {
			return errors.New(c.Message)
		}
		return errors.New("no handshake version negotiated")
	}

	requestID := newRequestID()
	switch version {
	case agentclient.V1:
		err = agentclientv1.DeleteConnection(ctx, httpClient, conn.Spec.URL, string(conn.UID), token, requestID)
	default:
		err = fmt.Errorf("negotiated handshake version %q has no client", version)
	}
	if err != nil {
		return fmt.Errorf("request-id %s: %w", requestID, err)
	}
	logger.LoadLoggerFromContext(ctx).Info().Str("url", conn.Spec.URL).Str("requestID", requestID).Msg("removed delivered kubeconfig")
	return nil
}

func setValid(conn *pmprovidersv1alpha1.Connection, status metav1.ConditionStatus, reason, msg string) {
	setCondition(conn, pmprovidersv1alpha1.ConnectionConditionValid, status, reason, msg)
}

func setKubeconfigDelivered(conn *pmprovidersv1alpha1.Connection, status metav1.ConditionStatus, reason, msg string) {
	setCondition(conn, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered, status, reason, msg)
}

func clearKubeconfigDelivered(conn *pmprovidersv1alpha1.Connection) {
	apimeta.RemoveStatusCondition(&conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
}

func setCondition(conn *pmprovidersv1alpha1.Connection, condType string, status metav1.ConditionStatus, reason, msg string) {
	apimeta.SetStatusCondition(&conn.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: conn.Generation,
	})
}
