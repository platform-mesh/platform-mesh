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

// Package bootstrap installs the kcp-side objects the access virtual workspace
// needs and verifies they came up.
package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	configapiexport "go.platform-mesh.io/account-operator/virtual-workspace/config/apiexport"
	configcontroller "go.platform-mesh.io/account-operator/virtual-workspace/config/controller"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/wait"
	kubeyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery"
	memory "k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/klog/v2"
	"sigs.k8s.io/yaml"
)

// APIExportName is the APIExport, and the APIExportEndpointSlice, this
// component installs and serves. It is not the API group it serves
// (access.platform-mesh.io): the export aggregates the access of the
// workspaces that bind it.
const APIExportName = "aggregate.access.platform-mesh.io"

const (
	// ControllerClusterRole is the role carrying everything the server needs
	// in this workspace, including the verb=access rule that gates the rest.
	ControllerClusterRole = "access-virtual-workspace-controller"

	// ServerIdentityBinding binds ControllerClusterRole to the identities
	// named by Options.ServerUsers; those names are deployment-specific.
	ServerIdentityBinding = "access-virtual-workspace-controller-server"
)

var apiExportEndpointSliceGVR = schema.GroupVersionResource{
	Group: "apis.kcp.io", Version: "v1alpha1", Resource: "apiexportendpointslices",
}

var logicalClusterGVR = schema.GroupVersionResource{
	Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters",
}

var createOnlyKinds = map[string]bool{"APIResourceSchema": true}

// Result reports what a successful bootstrap produced, so callers can
// print the values the server needs.
type Result struct {
	// WorkspacePath is the absolute path of the workspace the objects
	// were installed into.
	WorkspacePath string

	// APIExportEndpointSlice is the name to pass to the server's
	// --apiexport-endpointslice flag.
	APIExportEndpointSlice string

	// VirtualWorkspaceURLs are the per-shard URLs the slice resolved to.
	// Empty means the provider will discover nothing.
	VirtualWorkspaceURLs []string

	// ExportsClusterRef is the logical cluster ID of the workspace the
	// APIExport landed in, which is what a consumer APIBinding must
	// reference. Reported because the workspace is configurable, so no
	// committed example can carry it.
	ExportsClusterRef string
}

// Options configures Bootstrap.
type Options struct {
	// WorkspacePath is the absolute path the objects were installed
	// into, used only for reporting.
	WorkspacePath string

	// ServerUsers are the identities the server runs as, granted the
	// controller role in this workspace. kcp-operator mounts a client
	// certificate, so the server arrives as the User of its common name. At
	// least one is required: nothing else may run the server.
	ServerUsers []string

	// Timeout bounds the apply-and-verify loop.
	Timeout time.Duration
}

// Bootstrap applies the embedded manifests to the workspace cfg points at,
// then waits for the APIExport and its endpoint slice to become usable.
func Bootstrap(ctx context.Context, cfg *rest.Config, opts Options) (*Result, error) {
	if len(opts.ServerUsers) == 0 {
		return nil, errors.New("at least one server user is required: nothing else may run the server")
	}
	if opts.Timeout == 0 {
		opts.Timeout = 3 * time.Minute
	}

	logger := klog.FromContext(ctx)
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	dynamicClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build dynamic client: %w", err)
	}
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("build discovery client: %w", err)
	}
	cache := memory.NewMemCacheClient(discoveryClient)
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(cache)

	if err := preflight(discoveryClient, cfg.Host); err != nil {
		return nil, err
	}

	logger.Info("applying access virtual workspace assets", "workspace", opts.WorkspacePath)
	if err := applyFS(ctx, dynamicClient, mapper, cache, configapiexport.FS, configapiexport.Order); err != nil {
		return nil, fmt.Errorf("apply assets: %w", err)
	}

	logger.Info("applying controller role", "clusterRole", ControllerClusterRole)
	if err := applyFS(ctx, dynamicClient, mapper, cache, configcontroller.FS, configcontroller.Order); err != nil {
		return nil, fmt.Errorf("apply controller role: %w", err)
	}

	logger.Info("granting the controller role to the server identity", "users", opts.ServerUsers)
	if err := applyServerIdentityBinding(ctx, dynamicClient, mapper, cache, opts.ServerUsers); err != nil {
		return nil, fmt.Errorf("grant server identity: %w", err)
	}

	urls := waitForEndpointSlice(ctx, dynamicClient)

	exportsRef, err := exportsClusterRef(ctx, dynamicClient)
	if err != nil {
		return nil, err
	}

	return &Result{
		WorkspacePath:          opts.WorkspacePath,
		APIExportEndpointSlice: APIExportName,
		VirtualWorkspaceURLs:   urls,
		ExportsClusterRef:      exportsRef,
	}, nil
}

func preflight(client discovery.DiscoveryInterface, host string) error {
	groups, err := client.ServerGroups()
	if err != nil {
		return fmt.Errorf("cannot reach kcp at %s: %T: %w", host, err, err)
	}
	for _, g := range groups.Groups {
		if g.Name == "apis.kcp.io" {
			return nil
		}
	}
	return fmt.Errorf("%s does not serve apis.kcp.io — is this a kcp workspace?", host)
}

func exportsClusterRef(ctx context.Context, client dynamic.Interface) (string, error) {
	lc, err := client.Resource(logicalClusterGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading LogicalCluster of the exports workspace: %w", err)
	}
	ref := lc.GetAnnotations()["kcp.io/cluster"]
	if ref == "" {
		return "", fmt.Errorf("LogicalCluster of the exports workspace carries no kcp.io/cluster annotation")
	}
	return ref, nil
}

func applyFS(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, cache discovery.CachedDiscoveryInterface, fs embed.FS, order []string) error {
	logger := klog.FromContext(ctx)

	if err := verifyOrderCoversFS(fs, order); err != nil {
		return err
	}

	var lastErr error
	attempt := 0
	err := wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(ctx context.Context) (bool, error) {
		attempt++
		// Sequentially, stopping at the first failure: a later asset usually
		// depends on an earlier one, so continuing produces a pile of errors
		// whose first entry is the only real one.
		for _, name := range order {
			if err := applyFile(ctx, client, mapper, fs, name); err != nil {
				lastErr = err
				logger.V(2).Info("asset not applied yet, retrying", "file", name, "attempt", attempt, "err", err)
				cache.Invalidate()
				return false, nil
			}
		}
		logger.Info("assets applied", "files", len(order), "attempts", attempt)
		return true, nil
	})
	if err != nil && lastErr != nil {
		return fmt.Errorf("%w (last error: %v)", err, lastErr)
	}
	return err
}

// applyServerIdentityBinding binds ControllerClusterRole to the users the
// deployment names. The retry shape matches applyFS: the RBAC types are
// ordinary built-ins, but the workspace may still be settling when this runs.
func applyServerIdentityBinding(
	ctx context.Context,
	client dynamic.Interface,
	mapper meta.RESTMapper,
	cache discovery.CachedDiscoveryInterface,
	users []string,
) error {
	binding := map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRoleBinding",
		"metadata":   map[string]any{"name": ServerIdentityBinding},
		"roleRef": map[string]any{
			"apiGroup": "rbac.authorization.k8s.io",
			"kind":     "ClusterRole",
			"name":     ControllerClusterRole,
		},
		"subjects": serverSubjects(users),
	}

	raw, err := yaml.Marshal(binding)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", ServerIdentityBinding, err)
	}

	var lastErr error
	err = wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := applyResource(ctx, client, mapper, raw); err != nil {
			lastErr = err
			cache.Invalidate()
			return false, nil //nolint:nilerr // retried until the context ends; lastErr is reported then
		}
		return true, nil
	})
	if err != nil && lastErr != nil {
		return fmt.Errorf("%w (last error: %v)", err, lastErr)
	}
	return err
}

// serverSubjects renders the subject list, deduplicated so that repeating a
// flag does not produce a binding the API server rejects.
func serverSubjects(users []string) []any {
	var subjects []any
	seen := map[string]bool{}

	for _, name := range users {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		subjects = append(subjects, map[string]any{
			"apiGroup": "rbac.authorization.k8s.io",
			"kind":     "User",
			"name":     name,
		})
	}
	return subjects
}

func verifyOrderCoversFS(fs embed.FS, order []string) error {
	listed := make(map[string]bool, len(order))
	for _, n := range order {
		listed[n] = true
	}

	entries, err := fs.ReadDir(".")
	if err != nil {
		return fmt.Errorf("read embedded assets: %w", err)
	}

	var missing []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		if !listed[e.Name()] {
			missing = append(missing, e.Name())
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("embedded assets %v are not in the apply order; add them to Order", missing)
	}
	return nil
}

func applyFile(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, fs embed.FS, filename string) error {
	raw, err := fs.ReadFile(filename)
	if err != nil {
		return fmt.Errorf("read %s: %w", filename, err)
	}

	reader := kubeyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(raw)))
	var errs []error
	for i := 1; ; i++ {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read document %d of %s: %w", i, filename, err)
		}
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		if err := applyResource(ctx, client, mapper, doc); err != nil {
			errs = append(errs, fmt.Errorf("%s document %d: %w", filename, i, err))
		}
	}
	return kerrors.NewAggregate(errs)
}

func applyResource(ctx context.Context, client dynamic.Interface, mapper meta.RESTMapper, raw []byte) error {
	logger := klog.FromContext(ctx)

	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		return fmt.Errorf("unmarshal: %w", err)
	}

	gvk := u.GroupVersionKind()
	if gvk.Kind == "" {
		return errors.New("manifest has no kind")
	}

	m, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return fmt.Errorf("REST mapping for %s: %w", gvk, err)
	}

	resource := client.Resource(m.Resource).Namespace(u.GetNamespace())

	if createOnlyKinds[gvk.Kind] {
		return create(ctx, resource, u, gvk.Kind)
	}

	if _, err := resource.Get(ctx, u.GetName(), metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return create(ctx, resource, u, gvk.Kind)
		}
		return fmt.Errorf("get %s %s: %w", gvk.Kind, u.GetName(), err)
	}

	// Merged into the stored object rather than replacing it, because replacing it is not
	// idempotent: kcp defaults fields this manifest deliberately leaves out, and sending the
	// manifest back whole reads as clearing them.
	//
	// APIExportEndpointSlice is the case that bites. Its spec.export.path is omitted here so the
	// slice resolves to whichever workspace it was installed into; kcp fills the path in on
	// create, and then rejects an update that would empty it with "APIExport reference must not
	// be changed". Every re-run then fails — including the retry loop above and, because this runs
	// as an init container, every pod restart, which turns a restart into a permanent crash loop.
	patch, err := u.MarshalJSON()
	if err != nil {
		return fmt.Errorf("marshal %s %s: %w", gvk.Kind, u.GetName(), err)
	}

	if _, err := resource.Patch(ctx, u.GetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("patch %s %s: %w", gvk.Kind, u.GetName(), err)
	}
	logger.V(2).Info("updated", "kind", gvk.Kind, "name", u.GetName())
	return nil
}

func create(ctx context.Context, resource dynamic.ResourceInterface, u *unstructured.Unstructured, kind string) error {
	logger := klog.FromContext(ctx)

	_, err := resource.Create(ctx, u, metav1.CreateOptions{})
	switch {
	case err == nil:
		logger.Info("created", "kind", kind, "name", u.GetName())
		return nil
	case apierrors.IsAlreadyExists(err) && createOnlyKinds[kind]:
		logger.V(2).Info("exists", "kind", kind, "name", u.GetName())
		return nil
	default:
		return fmt.Errorf("create %s %s: %w", kind, u.GetName(), err)
	}
}

// waitForEndpointSlice returns the per-shard virtual workspace URLs the endpoint slice resolves to,
// waiting a while for them to appear but not insisting that they do.
//
// kcp only advertises endpoints on a slice once at least one workspace has an APIBinding to the
// export, so on a fresh installation the slice is legitimately empty: nothing has bound an export
// that has only just been created. Treating that as a failure deadlocks bootstrapping — the
// endpoints wait for a binding, the binding waits for a component that never finishes starting —
// and because this runs as an init container, the deadlock is a pod that never leaves Init.
//
// Nothing downstream needs the URLs. The server follows the slice with a watch and engages each
// cluster as it appears, so an empty slice at this point only means there is nothing to engage yet.
// They are still reported, because seeing them is the quickest confirmation that the export is
// being served.
func waitForEndpointSlice(ctx context.Context, client dynamic.Interface) []string {
	logger := klog.FromContext(ctx)

	// Short relative to the overall budget: this is worth pausing for, not worth spending the
	// whole timeout on.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	var urls []string
	err := wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(ctx context.Context) (bool, error) {
		slice, err := client.Resource(apiExportEndpointSliceGVR).Get(ctx, APIExportName, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}

		endpoints, found, err := unstructured.NestedSlice(slice.Object, "status", "endpoints")
		if err != nil || !found || len(endpoints) == 0 {
			logger.V(2).Info("waiting for APIExportEndpointSlice endpoints", "name", APIExportName)
			return false, nil //nolint:nilerr // a slice that cannot be read yet is waited for
		}

		urls = nil
		for _, e := range endpoints {
			entry, ok := e.(map[string]any)
			if !ok {
				continue
			}
			if u, ok := entry["url"].(string); ok && u != "" {
				urls = append(urls, u)
			}
		}
		return len(urls) > 0, nil
	})
	if err != nil {
		logger.Info("APIExportEndpointSlice has no virtual workspace endpoints yet; "+
			"this is expected until a workspace binds the export, and the server picks them up as they appear",
			"name", APIExportName)

		return nil
	}

	return urls
}
