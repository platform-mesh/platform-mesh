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
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"go.platform-mesh.io/provider-operator/internal/config"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const (
	// Retry cadences for the different non-terminal non-happy paths.
	retryUnreachable  = 30 * time.Second
	retryRejected     = 60 * time.Second
	retry202          = 10 * time.Second
	retryOther        = 30 * time.Second
	retrySATokenEmpty = 2 * time.Second

	// httpTimeout is the POST timeout per handshake attempt.
	httpTimeout = 30 * time.Second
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
		return ctrl.Result{}, nil
	}

	// Already delivered — nothing to do until spec changes. A spec
	// change (e.g. fresh registration token) bumps Generation and we re-run
	// the handshake.
	if isKubeconfigDelivered(conn) && conn.Status.ObservedGeneration == conn.Generation {
		return ctrl.Result{}, nil
	}

	result, dialErr := r.doReconcile(ctx, cl, conn, logicalClusterName(req.ClusterName))
	conn.Status.ObservedGeneration = conn.Generation

	if err := cl.Status().Update(ctx, conn); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, fmt.Errorf("update Connection status: %w", err)
	}
	return result, dialErr
}

// logicalClusterName strips the multi-provider prefix
// ("<provider-name><separator>") from a cluster name, leaving the kcp
// logical cluster name used to build the workspace URL delivered in the
// /connect handshake body.
func logicalClusterName(name multicluster.ClusterName) string {
	if _, lc, found := strings.Cut(string(name), config.ProviderSeparator); found {
		return lc
	}
	return string(name)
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

// isKubeconfigDelivered reports whether the Connection currently holds a
// KubeconfigDelivered=True condition.
func isKubeconfigDelivered(conn *pmprovidersv1alpha1.Connection) bool {
	c := apimeta.FindStatusCondition(conn.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
	return c != nil && c.Status == metav1.ConditionTrue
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
