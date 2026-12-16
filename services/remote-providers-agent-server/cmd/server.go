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

// Package cmd runs remote-providers-agent-server, the HTTP server that
// receives kubeconfigs from Platform Mesh. The Tenant and TenantConnection
// controllers run in remote-providers-agent-operator.
package cmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/pflag"
	"golang.org/x/net/netutil"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	pmmws "go.platform-mesh.io/golang-commons/middleware"
	agentclient "go.platform-mesh.io/remote-providers-agent-server/client"
	agentserver "go.platform-mesh.io/remote-providers-agent-server/pkg/server"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/certwatcher"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// Startup grace for cache sync before the server begins accepting traffic.
const cacheSyncTimeout = 2 * time.Minute

// Execute runs the remote-providers-agent-server binary.
func Execute() {
	var (
		pathPrefix  string
		namespace   string
		tlsCertFile string
		tlsKeyFile  string
		listen      string
		metricsAddr string
		probeAddr   string
		logLevel    string
		logNoJSON   bool
		enableHTTP2 bool
	)

	pflag.StringVar(&pathPrefix, "path-prefix", "", "URL path prefix to mount /versions and /vN/connections under. It must start with /. Leave empty for root. Use when fronting the server with an ingress that preserves a prefix (e.g. \"/platform-mesh\").")
	pflag.StringVar(&namespace, "namespace", "", "Namespace the agent keeps its objects in, such as the registration token and kubeconfig Secrets. Required.")
	pflag.StringVar(&tlsCertFile, "tls-cert-file", "", "Path to PEM-encoded TLS cert for the server. Leave empty to serve plain HTTP (expects TLS termination upstream).")
	pflag.StringVar(&tlsKeyFile, "tls-key-file", "", "Path to PEM-encoded TLS key for the server. Must be set together with --tls-cert-file.")
	pflag.StringVar(&listen, "listen", ":8443", "Listen address for the server.")
	pflag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Metrics listen address.")
	pflag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Health probe listen address.")
	pflag.StringVar(&logLevel, "log-level", "info", "Set the log level")
	pflag.BoolVar(&logNoJSON, "no-json", false, "Disable JSON logging")
	pflag.BoolVar(&enableHTTP2, "enable-http2", false, "Enable HTTP/2 for the server. Disabled by default to reduce the attack surface (CVE-2023-44487 et al.).")
	pflag.Parse()

	logcfg := logger.DefaultConfig()
	logcfg.Name = "remote-providers-agent-server"
	logcfg.Level = logLevel
	logcfg.NoJSON = logNoJSON
	log, err := logger.New(logcfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "unable to build logger: %v\n", err)
		os.Exit(1)
	}
	ctrl.SetLogger(log.Logr())
	setupLog := ctrl.Log.WithName("setup")

	if (tlsCertFile == "") != (tlsKeyFile == "") {
		setupLog.Error(fmt.Errorf("flag combination invalid"), "--tls-cert-file and --tls-key-file must be set together, or both left empty")
		os.Exit(1)
	}
	if namespace == "" {
		setupLog.Error(fmt.Errorf("flag missing"), "--namespace is required")
		os.Exit(1)
	}
	pathPrefix, err = pathPrefixFrom(pathPrefix)
	if err != nil {
		setupLog.Error(err, "invalid --path-prefix")
		os.Exit(1)
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(remotev1alpha1.AddToScheme(scheme))

	// Manager provides the shared cache, field indexer, and health /
	// metrics endpoints. It runs no reconcilers. It caches the Secrets in the
	// namespace: every request reads a registration token Secret before the
	// caller is authenticated.
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: scheme,
		Cache: cache.Options{
			ByObject: map[ctrlruntimeclient.Object]cache.ByObject{
				&corev1.Secret{}: {Namespaces: map[string]cache.Config{namespace: {}}},
			},
		},
		Metrics: metricsserver.Options{
			BindAddress: metricsAddr,
		},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         false,
	})
	if err != nil {
		setupLog.Error(err, "unable to build manager")
		os.Exit(1)
	}

	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &remotev1alpha1.Tenant{}, agentserver.TenantTokenIDField, agentserver.TenantTokenID); err != nil {
		setupLog.Error(err, "unable to index Tenants by tokenID")
		os.Exit(1)
	}

	v1Handler := &agentserver.Handler{
		Client:    mgr.GetClient(),
		Scheme:    mgr.GetScheme(),
		Namespace: namespace,
		Recorder:  mgr.GetEventRecorder("remote-providers-agent-server"),
	}

	// Mux routes: unauthenticated /versions probe + PUT/DELETE on
	// /vN/connections/{connectionID} per supported protocol version.
	// When adding v2, mount the v2 handler here and extend
	// agentclient.SupportedVersions.
	mux := http.NewServeMux()
	mux.Handle(pathPrefix+agentclient.VersionsPath, agentserver.VersionsHandler())
	v1ConnectionPattern := pathPrefix + agentclient.ConnectionsPath(agentclient.V1) + "{" + agentserver.ConnectionIDPathValue + "}"
	mux.Handle(http.MethodPut+" "+v1ConnectionPattern, v1Handler)
	mux.Handle(http.MethodDelete+" "+v1ConnectionPattern, v1Handler)

	// Shared middleware chain: OTel tracing, Sentry panic recovery,
	// request-scoped logger, request-id. auth=false because we do our
	// own Bearer-JWT auth in the connection handler.
	var handler http.Handler = mux
	for _, mw := range pmmws.CreateMiddleware(log, false) {
		handler = mw(handler)
	}

	var getCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	if tlsCertFile != "" {
		certWatcher, err := certwatcher.New(tlsCertFile, tlsKeyFile)
		if err != nil {
			setupLog.Error(err, "unable to load TLS certificate")
			os.Exit(1)
		}
		if err := mgr.Add(certWatcher); err != nil {
			setupLog.Error(err, "unable to add TLS certificate watcher")
			os.Exit(1)
		}
		getCertificate = certWatcher.GetCertificate
	}

	connectServer := &connectHTTPRunnable{
		listen:         listen,
		getCertificate: getCertificate,
		enableHTTP2:    enableHTTP2,
		handler:        handler,
		cache:          mgr.GetCache(),
	}
	if err := mgr.Add(connectServer); err != nil {
		setupLog.Error(err, "unable to add server runnable")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up healthz")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", connectServer.readyz); err != nil {
		setupLog.Error(err, "unable to set up readyz")
		os.Exit(1)
	}

	setupLog.Info("starting connect server", "listen", listen, "pathPrefix", pathPrefix)
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "manager stopped with error")
		os.Exit(1)
	}
}

// connectHTTPRunnable is a manager.Runnable that serves the /versions
// probe and the versioned connection handlers. It waits for the shared
// cache to sync before accepting traffic so handler List/Get calls hit
// a populated cache. When getCertificate is nil the server runs plain
// HTTP (for setups where TLS terminates at an upstream gateway).
type connectHTTPRunnable struct {
	listen         string
	getCertificate func(*tls.ClientHelloInfo) (*tls.Certificate, error)
	enableHTTP2    bool
	handler        http.Handler
	cache          cacheSyncer

	listening atomic.Bool
}

// readyz is a healthz.Checker that passes once the server accepts
// connections. It starts only after the cache has synced.
func (r *connectHTTPRunnable) readyz(*http.Request) error {
	if !r.listening.Load() {
		return errors.New("not accepting connections yet")
	}
	return nil
}

// cacheSyncer narrows cache.Cache to the one method we need, so tests
// can swap it.
type cacheSyncer interface {
	WaitForCacheSync(ctx context.Context) bool
}

// Start implements manager.Runnable.
func (r *connectHTTPRunnable) Start(ctx context.Context) error {
	syncCtx, cancel := context.WithTimeout(ctx, cacheSyncTimeout)
	defer cancel()
	if !r.cache.WaitForCacheSync(syncCtx) {
		return fmt.Errorf("server: cache failed to sync within %s", cacheSyncTimeout)
	}

	// Timeouts for a public endpoint, against slow or stuck clients. Floods
	// still need protection in front of the server.
	srv := &http.Server{
		Addr:              r.listen,
		Handler:           r.handler,
		BaseContext:       func(_ net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ln, err := net.Listen("tcp", r.listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", r.listen, err)
	}
	ln = netutil.LimitListener(ln, 256)
	r.listening.Store(true)
	if r.getCertificate != nil {
		tlsConfig := &tls.Config{GetCertificate: r.getCertificate, NextProtos: []string{"h2", "http/1.1"}}
		if !r.enableHTTP2 {
			tlsConfig.NextProtos = []string{"http/1.1"}
		}
		ln = tls.NewListener(ln, tlsConfig)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		return nil
	case err := <-errCh:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}

var _ manager.Runnable = (*connectHTTPRunnable)(nil)

// pathPrefixFrom checks the --path-prefix flag and trims trailing slashes, so
// the routes can be appended to it. Empty means the root.
func pathPrefixFrom(flag string) (string, error) {
	if flag != "" && !strings.HasPrefix(flag, "/") {
		return "", fmt.Errorf("--path-prefix %q must start with /", flag)
	}
	return strings.TrimRight(flag, "/"), nil
}
