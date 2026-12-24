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

// Package kubetls contains helpers to carry the TLS trust of a rest.Config
// over to cluster metadata the gateway uses.
package kubetls

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"k8s.io/client-go/rest"
)

// CAData returns the CA of cfg, reading CAFile if the CA is not inline.
// In-cluster configs and kubeconfigs with certificate-authority reference the
// CA by path, but the gateway has no access to the listener's files.
func CAData(cfg *rest.Config) ([]byte, error) {
	if cfg == nil {
		return nil, nil
	}
	if len(cfg.CAData) > 0 {
		return cfg.CAData, nil
	}
	if cfg.CAFile != "" {
		data, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read CA file: %w", err)
		}
		return data, nil
	}
	return nil, nil
}

// CADataFor returns the CA of cfg for a connection to host, but only if host
// is the same server cfg talks to. For any other host cfg's CA says nothing
// about the server's certificate, and nil is returned.
func CADataFor(cfg *rest.Config, host string) ([]byte, error) {
	if cfg == nil || !SameServer(cfg.Host, host) {
		return nil, nil
	}
	return CAData(cfg)
}

// SameServer reports whether two API server URLs address the same server:
// same scheme and host:port, ignoring any path. Hosts without a scheme
// default to https, as in client-go. The names of the in-cluster API server
// Service and the address in KUBERNETES_SERVICE_HOST/PORT count as one
// server.
func SameServer(a, b string) bool {
	ka, okA := serverKey(a)
	kb, okB := serverKey(b)
	return okA && okB && ka == kb
}

const inClusterKey = "https://kubernetes.default.svc:443"

func serverKey(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		port = "443"
		if scheme == "http" {
			port = "80"
		}
	}

	if scheme == "https" && port == "443" && isInClusterServiceName(host) {
		return inClusterKey, true
	}
	if envHost := os.Getenv("KUBERNETES_SERVICE_HOST"); scheme == "https" && envHost != "" && host == strings.ToLower(envHost) {
		envPort := os.Getenv("KUBERNETES_SERVICE_PORT")
		if envPort == "" {
			envPort = "443"
		}
		if port == envPort {
			return inClusterKey, true
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port), true
}

func isInClusterServiceName(host string) bool {
	switch host {
	case "kubernetes", "kubernetes.default", "kubernetes.default.svc":
		return true
	}
	return strings.HasPrefix(host, "kubernetes.default.svc.")
}
