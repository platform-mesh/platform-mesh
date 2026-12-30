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

package quickstart

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	registryImage = "registry:3"
	// registryPort is the port the registry listens on in its container.
	registryPort = "5000"
)

// localRegistry is the OCI registry a snapshot is published to: a container
// next to the kind node on kind's network.
type localRegistry struct {
	// url is the address recorded in everything published, the one the
	// cluster pulls from: http://<container name>:5000. The nodes resolve
	// the name through the DNS of kind's network, and pods through the
	// nodes. This machine cannot resolve it and goes through
	// registryProxy. The http:// tells
	// the ocm CLI, the ocm-k8s-toolkit and the operator that the registry
	// speaks plain HTTP.
	url string
	// pushHost is the registry on the loopback interface of the host.
	// docker pushes there: it treats 127.0.0.0/8 as insecure without any
	// daemon configuration.
	pushHost string
}

// host is url without the scheme.
func (r localRegistry) host() string {
	return strings.TrimPrefix(r.url, "http://")
}

func registryName(cluster string) string {
	return cluster + "-registry"
}

// kindNetwork is the container network kind puts its nodes on.
func kindNetwork() string {
	if n := os.Getenv("KIND_EXPERIMENTAL_DOCKER_NETWORK"); n != "" {
		return n
	}
	return "kind"
}

// ensureRegistry starts the registry container unless it runs, and returns
// its addresses. The content lives in a volume, so it survives the container.
func (s *snapshot) ensureRegistry(ctx context.Context) (localRegistry, error) {
	name := registryName(s.o.Name)

	address, err := s.registryAddress(ctx, name)
	if err != nil {
		_ = s.run(ctx, "", nil, "docker", "rm", "-f", name)
		if err := s.startRegistry(ctx, name, kindNetwork()); err != nil {
			return localRegistry{}, fmt.Errorf("starting the registry: %w", err)
		}
		if address, err = s.registryAddress(ctx, name); err != nil {
			return localRegistry{}, err
		}
	}

	if err := waitHTTP(ctx, "http://"+address.pushHost+"/v2/", "", 30*time.Second); err != nil {
		return localRegistry{}, fmt.Errorf("the registry does not answer: %w", err)
	}
	return address, nil
}

func (s *snapshot) startRegistry(ctx context.Context, name, network string) error {
	return s.run(ctx, "", nil, "docker", "run", "-d", "--restart=always", "--name", name, "--network", network,
		"-v", name+"-data:/var/lib/registry", "-p", "127.0.0.1::"+registryPort, registryImage)
}

// registryAddress reads the addresses of the running registry container.
func (s *snapshot) registryAddress(ctx context.Context, name string) (localRegistry, error) {
	format := fmt.Sprintf(`{{.State.Running}} {{(index (index .NetworkSettings.Ports "%s/tcp") 0).HostPort}}`, registryPort)
	out, err := s.output(ctx, "", nil, "docker", "inspect", "-f", format, name)
	if err != nil {
		return localRegistry{}, err
	}
	fields := strings.Fields(out)
	if len(fields) != 2 || fields[0] != "true" {
		return localRegistry{}, fmt.Errorf("registry container %s is not running", name)
	}
	return localRegistry{
		url:      "http://" + name + ":" + registryPort,
		pushHost: "127.0.0.1:" + fields[1],
	}, nil
}

// registryProxy starts an HTTP proxy for the release tools. They publish
// to the registry under the address the cluster pulls from, but this
// machine cannot resolve container names (and with Docker Desktop cannot
// reach container addresses either). The proxy sends
// those requests to the registry's port on 127.0.0.1. It returns the
// proxy's URL, to use as HTTP_PROXY, and stops when ctx is done.
func registryProxy(ctx context.Context, registry localRegistry) (string, error) {
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("starting the registry proxy: %w", err)
	}
	forwardToRegistry := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: registry.pushHost})
	server := &http.Server{
		// The Host header keeps the registry's container name, so the
		// upload URLs the registry returns use that name too, and the
		// tools send them through this proxy as well.
		Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Host != registry.host() {
				http.Error(w, "the registry proxy of pmctl quickstart only serves "+registry.host(), http.StatusBadGateway)
				return
			}
			forwardToRegistry.ServeHTTP(w, req)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()

	proxyURL := "http://" + listener.Addr().String()
	if err := waitHTTP(ctx, registry.url+"/v2/", proxyURL, 10*time.Second); err != nil {
		return "", fmt.Errorf("the registry does not answer through the proxy: %w", err)
	}
	return proxyURL, nil
}

// waitHTTP waits until a GET of target is answered with 200, through the
// HTTP proxy at proxyURL unless that is empty.
func waitHTTP(ctx context.Context, target, proxyURL string, timeout time.Duration) error {
	client := &http.Client{Timeout: 5 * time.Second}
	if proxyURL != "" {
		parsedProxyURL, err := url.Parse(proxyURL)
		if err != nil {
			return err
		}
		client.Transport = &http.Transport{Proxy: http.ProxyURL(parsedProxyURL)}
	}
	var last error
	err := wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return false, err
		}
		resp, err := client.Do(req)
		if err != nil {
			last = err
			return false, nil //nolint:nilerr // retried, the error is kept
		}
		_ = resp.Body.Close()
		last = fmt.Errorf("%s: %s", target, resp.Status)
		return resp.StatusCode == http.StatusOK, nil
	})
	if err != nil && last != nil {
		return last
	}
	return err
}

// configureNodes makes containerd on every node of the cluster pull from the
// registry over plain HTTP, with a hosts.toml for its address. The certs.d
// directory is containerd's default in kind nodes and is read on every pull,
// so nothing is restarted.
func (o *Options) configureNodes(registry localRegistry) error {
	provider, err := newKindProvider(o.ContainerRuntime)
	if err != nil {
		return err
	}
	nodes, err := provider.ListNodes(o.Name)
	if err != nil {
		return fmt.Errorf("listing the nodes of kind cluster %q: %w", o.Name, err)
	}
	dir := "/etc/containerd/certs.d/" + registry.host()
	hosts := fmt.Sprintf("server = %[1]q\n\n[host.%[1]q]\n  capabilities = [\"pull\", \"resolve\"]\n  skip_verify = true\n", registry.url)
	for _, node := range nodes {
		if err := node.Command("mkdir", "-p", dir).Run(); err != nil {
			return fmt.Errorf("configuring the registry on node %s: %w", node, err)
		}
		if err := node.Command("cp", "/dev/stdin", dir+"/hosts.toml").SetStdin(strings.NewReader(hosts)).Run(); err != nil {
			return fmt.Errorf("configuring the registry on node %s: %w", node, err)
		}
	}
	return nil
}

// removeRegistry removes the registry container and its volume. Neither
// existing is not an error.
func removeRegistry(ctx context.Context, cluster string) {
	name := registryName(cluster)
	_ = runQuiet(ctx, "docker", "rm", "-f", name)
	_ = runQuiet(ctx, "docker", "volume", "rm", "-f", name+"-data")
}
