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

package subroutines

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"
	"go.platform-mesh.io/subroutines"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Cleanup owns the installation finalizer so teardown cannot remove credentials
// or controllers before the resources depending on them have disappeared.
type Cleanup struct {
	runtime       ctrlruntimeclient.Client
	infra         ctrlruntimeclient.Client
	helper        KcpHelper
	kcpURL        string
	runtimeServer string
	infraServer   string
}

func NewCleanup(runtimeClient, infraClient ctrlruntimeclient.Client, helper KcpHelper, kcpURL string, servers ...string) *Cleanup {
	if infraClient == nil {
		infraClient = runtimeClient
	}
	cleanup := &Cleanup{runtime: ownership.UnwrapClient(runtimeClient), infra: ownership.UnwrapClient(infraClient), helper: helper, kcpURL: kcpURL}
	if len(servers) == 2 {
		cleanup.runtimeServer, cleanup.infraServer = servers[0], servers[1]
	}
	return cleanup
}

func (r *Cleanup) resolveServer(server string) (string, error) {
	server = strings.TrimSuffix(server, "/")
	if server != "" && server == strings.TrimSuffix(r.runtimeServer, "/") {
		return "runtime", nil
	}
	if server != "" && server == strings.TrimSuffix(r.infraServer, "/") {
		return "infra", nil
	}
	return "", fmt.Errorf("deployment targets an unrecognized cluster; refusing resource discovery")
}

func (r *Cleanup) GetName() string { return "CleanupSubroutine" }
func (r *Cleanup) Finalizers(_ ctrlruntimeclient.Object) []string {
	return []string{ProvidersecretSubroutineFinalizer}
}
func (r *Cleanup) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	pm := obj.(*pmcorev1alpha1.PlatformMesh)
	inv, err := ownership.Load(ctx, r.runtime, pm)
	if err != nil {
		return subroutines.OK(), err
	}
	if inv.Phase == "" {
		err = ownership.SetPhase(ctx, r.runtime, pm, "providers")
	}
	return subroutines.OK(), err
}

var cleanupPhases = []string{"providers", "kcp", "services", "infra", "controllers", "resources", "sources", "secrets"}

func (r *Cleanup) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	pm := obj.(*pmcorev1alpha1.PlatformMesh)
	unlock := ownership.Fence(pm.UID)
	defer unlock()
	inv, err := ownership.Load(ctx, r.runtime, pm)
	if err != nil {
		return subroutines.OK(), err
	}
	if inv.Phase == "complete" {
		return subroutines.OK(), r.complete(ctx, pm)
	}
	if inv.Phase == "" {
		// An inventory is created before installation starts. Without it, old
		// installations must reconcile ownership before they can be torn down.
		if err := r.checkLegacy(ctx, pm); err != nil {
			return subroutines.OK(), err
		}
		inv.Phase = "providers"
	}
	start := slices.Index(cleanupPhases, inv.Phase)
	if start < 0 {
		return subroutines.OK(), fmt.Errorf("unknown cleanup phase %q", inv.Phase)
	}
	for _, e := range slices.Clone(inv.Entries) {
		if slices.Index(cleanupPhases, cleanupPhase(e)) < start {
			continue
		}
		if e.Target == "kcp" {
			continue
		}
		if e.Kind != "HelmRelease" && e.Kind != "Application" && !artifactProducer(e.Kind) {
			continue
		}
		cl, err := r.targetClient(ctx, e)
		if err != nil {
			return subroutines.OK(), err
		}
		live := objectFor(e)
		err = cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(live), live)
		if isGone(err) {
			if err := ownership.Remove(ctx, r.runtime, pm, e); err != nil {
				return subroutines.OK(), err
			}
			continue
		}
		if err != nil {
			return subroutines.OK(), err
		}
		if e.UID != "" && e.UID != live.GetUID() {
			return subroutines.OK(), fmt.Errorf("%s %s/%s changed UID; refusing artifact discovery", e.Kind, e.Namespace, e.Name)
		}
		if e.UID == "" && live.GetLabels()[ownership.UIDLabel] != string(pm.UID) {
			return subroutines.OK(), fmt.Errorf("cannot verify artifact producer ownership")
		}
		if e.Kind == "HelmRelease" || e.Kind == "Application" {
			if err := r.captureRelease(ctx, pm, e, live); err != nil {
				return subroutines.OK(), err
			}
		}
		if artifactProducer(e.Kind) {
			if err := r.captureArtifacts(ctx, pm, e, live); err != nil {
				return subroutines.OK(), err
			}
		}
	}
	for _, phase := range cleanupPhases[start:] {
		if err := ownership.SetPhase(ctx, r.runtime, pm, phase); err != nil {
			return subroutines.OK(), err
		}
		logger.LoadLoggerFromContext(ctx).Info().Str("phase", phase).Msg("Cleaning up PlatformMesh")
		var pending bool
		if phase == "providers" {
			pending, err = r.deleteProviders(ctx, pm)
		} else {
			// Reload: Resource reconciliation and artifact discovery may have added
			// entries since the previous phase.
			inv, err = ownership.Load(ctx, r.runtime, pm)
			if err == nil {
				pending, err = r.deletePhase(ctx, pm, inv, phase)
			}
		}
		if err != nil {
			return subroutines.OK(), fmt.Errorf("cleanup %s: %w", phase, err)
		}
		if pending {
			return subroutines.StopWithRequeue(DefaultRequeueInterval, "Waiting for "+phase+" cleanup"), nil
		}
	}
	return subroutines.OK(), r.complete(ctx, pm)
}

func (r *Cleanup) complete(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh) error {
	if err := ownership.SetPhase(ctx, r.runtime, pm, "complete"); err != nil {
		return err
	}
	cm := &corev1.ConfigMap{}
	if err := r.runtime.Get(ctx, ownership.Key(pm), cm); err != nil {
		return err
	}
	for _, ref := range cm.OwnerReferences {
		if ref.UID == pm.UID {
			return nil
		}
	}
	patch := ctrlruntimeclient.MergeFrom(cm.DeepCopy())
	// Only the completed inventory is eligible for garbage collection. All
	// installation resources have been confirmed absent at this point.
	cm.OwnerReferences = append(cm.OwnerReferences, metav1.OwnerReference{APIVersion: pmcorev1alpha1.SchemeGroupVersion.String(), Kind: "PlatformMesh", Name: pm.Name, UID: pm.UID})
	return r.runtime.Patch(ctx, cm, patch)
}

func (r *Cleanup) checkLegacy(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh) error {
	for _, cl := range []ctrlruntimeclient.Client{r.runtime, r.infra} {
		for _, gvk := range []schema.GroupVersionKind{
			{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"},
			{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application"},
			{Group: "delivery.ocm.software", Version: "v1alpha1", Kind: "Resource"},
		} {
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
			err := cl.List(ctx, list, ctrlruntimeclient.InNamespace(pm.Namespace))
			if isGone(err) {
				continue
			}
			if err != nil {
				return err
			}
			if len(list.Items) != 0 {
				return fmt.Errorf("cleanup inventory missing; reconcile legacy installation ownership before deleting PlatformMesh")
			}
		}
	}
	return nil
}

func (r *Cleanup) deleteProviders(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh) (bool, error) {
	list := &pmprovidersv1alpha1.ManagedProviderList{}
	if err := r.runtime.List(ctx, list, ctrlruntimeclient.InNamespace(pm.Namespace)); err != nil {
		return false, err
	}
	pending := false
	for i := range list.Items {
		p := &list.Items[i]
		if p.Spec.PlatformMeshReference.Name != pm.Name {
			continue
		}
		if p.DeletionTimestamp.IsZero() {
			if err := r.runtime.Delete(ctx, p, ctrlruntimeclient.Preconditions{UID: ptr.To(p.UID)}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return false, err
			}
		}
		pending = true
	}
	return pending, nil
}

func isGone(err error) bool { return apierrors.IsNotFound(err) || meta.IsNoMatchError(err) }

// childEntry records a discovered object under its producer; credentials and
// certificates are removed last whatever phase the producer belongs to.
func childEntry(target string, parent ownership.Entry, child *unstructured.Unstructured) ownership.Entry {
	e := ownership.Entry{Target: target, APIVersion: child.GetAPIVersion(), Kind: child.GetKind(), Namespace: child.GetNamespace(), Name: child.GetName(), UID: child.GetUID(), Phase: cleanupPhase(parent), Parent: &parent}
	if slices.Contains([]string{"Secret", "Certificate", "Issuer"}, e.Kind) {
		e.Phase = "secrets"
	}
	return e
}

func objectFor(entry ownership.Entry) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.FromAPIVersionAndKind(entry.APIVersion, entry.Kind))
	obj.SetNamespace(entry.Namespace)
	obj.SetName(entry.Name)
	return obj
}

func cleanupPhase(entry ownership.Entry) string {
	if entry.Phase != "" {
		return entry.Phase
	}
	if entry.Target == "kcp" {
		return "kcp"
	}
	switch entry.Kind {
	case "HelmRelease", "Application":
		if entry.Name == "infra" {
			return "infra"
		}
		switch entry.Name {
		case "kcp-operator", "keycloak-operator", "cnpg-operator", "etcd-druid", "cert-manager", "prometheus-operator-crds", "opentelemetry-operator":
			return "controllers"
		}
		return "services"
	case "Resource", "Component", "Repository":
		return "resources"
	case "OCIRepository", "GitRepository", "HelmRepository", "AppProject":
		return "sources"
	case "Secret", "Certificate", "Issuer", "ConfigMap":
		return "secrets"
	default:
		return "infra"
	}
}

func (r *Cleanup) targetClient(ctx context.Context, entry ownership.Entry) (ctrlruntimeclient.Client, error) {
	switch entry.Target {
	case "runtime":
		return r.runtime, nil
	case "infra":
		return r.infra, nil
	case "kcp":
		cfg, err := buildKubeconfig(ctx, r.runtime, r.kcpURL)
		if err != nil {
			return nil, err
		}
		return r.helper.NewKcpClient(rest.CopyConfig(cfg), entry.Workspace)
	default:
		return nil, fmt.Errorf("unknown inventory target %q", entry.Target)
	}
}

func (r *Cleanup) deletePhase(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh, inv *ownership.Inventory, phase string) (bool, error) {
	entries := slices.Clone(inv.Entries)
	// Workspace deletion preserves API bindings until workspace contents have
	// finalized. Do not remove those bindings/exports out from under it.
	ownedWorkspaces := map[string]bool{}
	for _, e := range entries {
		if e.Target == "kcp" && e.Kind == "Workspace" {
			ownedWorkspaces[e.Workspace+":"+e.Name] = true
		}
	}
	candidates := []ownership.Entry{}
	waitingForRelease := false
	liveObjects := map[string]*unstructured.Unstructured{}
	for _, e := range entries {
		if cleanupPhase(e) != phase {
			continue
		}
		if e.Parent != nil {
			parentClient, err := r.targetClient(ctx, *e.Parent)
			if err != nil {
				return false, err
			}
			parent := objectFor(*e.Parent)
			err = parentClient.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(parent), parent)
			if err == nil {
				if e.Parent.UID != "" && parent.GetUID() != e.Parent.UID {
					return false, fmt.Errorf("artifact producer changed UID")
				}
				waitingForRelease = true
				continue
			}
			if !isGone(err) {
				return false, err
			}
		}
		if phase == "kcp" && ownedWorkspaces[e.Workspace] && e.Kind != "Workspace" {
			continue
		}
		cl, err := r.targetClient(ctx, e)
		if err != nil {
			return false, err
		}
		obj := objectFor(e)
		err = cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), obj)
		if isGone(err) {
			if err := ownership.Remove(ctx, r.runtime, pm, e); err != nil {
				return false, err
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if e.UID == "" {
			if obj.GetLabels()[ownership.UIDLabel] != string(pm.UID) {
				return false, fmt.Errorf("cannot verify ownership of %s %s/%s", e.Kind, e.Namespace, e.Name)
			}
			e.UID = obj.GetUID()
			if err := ownership.Record(ctx, r.runtime, pm, e); err != nil {
				return false, err
			}
		}
		if obj.GetUID() != e.UID {
			return false, fmt.Errorf("%s %s/%s changed UID; refusing deletion", e.Kind, e.Namespace, e.Name)
		}
		candidates = append(candidates, e)
		liveObjects[entryKey(e)] = obj
	}
	blocked := crdProviders(entries, phase)
	remaining := slices.DeleteFunc(slices.Clone(candidates), func(e ownership.Entry) bool { return blocked[entryKey(e)] })
	waitingForRelease = waitingForRelease || len(remaining) != len(candidates)
	candidates = remaining
	if len(candidates) == 0 {
		return waitingForRelease, nil
	}
	// Only delete the outermost dependency batch. Lower batches remain alive
	// until all dependents have completed their finalizers.
	selected := cleanupBatch(candidates, liveObjects, phase)
	if len(selected) == 0 {
		return false, fmt.Errorf("cyclic deployment dependencies prevent cleanup")
	}
	for _, e := range selected {
		cl, err := r.targetClient(ctx, e)
		if err != nil {
			return false, err
		}
		obj := liveObjects[entryKey(e)]
		if !obj.GetDeletionTimestamp().IsZero() {
			continue
		}
		if err := cl.Delete(ctx, obj, ctrlruntimeclient.Preconditions{UID: ptr.To(e.UID)}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return false, err
		}
	}
	return true, nil
}

// A release shipping a CRD must outlive instances of that API owned by other
// releases: their finalizers run in the controller the release provides.
func crdProviders(entries []ownership.Entry, phase string) map[string]bool {
	blocked := map[string]bool{}
	for _, crd := range entries {
		if crd.Kind != "CustomResourceDefinition" || crd.Parent == nil || cleanupPhase(crd) != phase {
			continue
		}
		_, group, _ := strings.Cut(crd.Name, ".")
		provider := entryKey(*crd.Parent)
		for _, e := range entries {
			if e.Kind != "CustomResourceDefinition" && cleanupPhase(e) == phase && strings.HasPrefix(e.APIVersion, group+"/") && (e.Parent == nil || entryKey(*e.Parent) != provider) {
				blocked[provider] = true
			}
		}
	}
	return blocked
}

func entryKey(e ownership.Entry) string {
	return e.Target + "/" + e.Workspace + "/" + e.APIVersion + "/" + e.Kind + "/" + e.Namespace + "/" + e.Name
}

func cleanupBatch(entries []ownership.Entry, live map[string]*unstructured.Unstructured, phase string) []ownership.Entry {
	if phase == "kcp" {
		priority := func(e ownership.Entry) int {
			path := e.Workspace + ":" + e.Name
			switch {
			case path == "root:platform-mesh-system" || strings.HasPrefix(path, "root:platform-mesh-system:"):
				return 0
			case path == "root:providers" || strings.HasPrefix(path, "root:providers:"):
				return 1
			default:
				return 2
			}
		}
		maxPriority := -1
		for _, e := range entries {
			if e.Kind == "Workspace" {
				maxPriority = max(maxPriority, priority(e))
			}
		}
		maxDepth := -1
		for _, e := range entries {
			if e.Kind == "Workspace" && priority(e) == maxPriority {
				maxDepth = max(maxDepth, strings.Count(e.Workspace, ":"))
			}
		}
		if maxDepth >= 0 {
			return slices.DeleteFunc(slices.Clone(entries), func(e ownership.Entry) bool {
				return e.Kind != "Workspace" || priority(e) != maxPriority || strings.Count(e.Workspace, ":") != maxDepth
			})
		}
		return entries
	}
	dependencies := map[string]bool{}
	maxWave := math.MinInt
	for _, e := range entries {
		obj := live[entryKey(e)]
		deps, _, _ := unstructured.NestedSlice(obj.Object, "spec", "dependsOn")
		for _, dep := range deps {
			m, ok := dep.(map[string]any)
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			ns, _ := m["namespace"].(string)
			if ns == "" {
				ns = e.Namespace
			}
			dependencies[e.Target+"/"+ns+"/"+name] = true
		}
		wave, _ := strconv.Atoi(obj.GetAnnotations()["argocd.argoproj.io/sync-wave"])
		maxWave = max(maxWave, wave)
	}
	result := []ownership.Entry{}
	for _, e := range entries {
		if dependencies[e.Target+"/"+e.Namespace+"/"+e.Name] {
			continue
		}
		if e.Kind == "Application" {
			wave, _ := strconv.Atoi(live[entryKey(e)].GetAnnotations()["argocd.argoproj.io/sync-wave"])
			if wave < maxWave {
				continue
			}
		}
		result = append(result, e)
	}
	return result
}

// Helm's stored manifest and Argo's resource inventory identify objects that
// may be retained by uninstall. Capture them while the release still exists.
func (r *Cleanup) captureRelease(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh, entry ownership.Entry, obj *unstructured.Unstructured) error {
	var target, helmName, helmNS string
	objects := []*unstructured.Unstructured{}
	if entry.Kind == "Application" {
		server, _, _ := unstructured.NestedString(obj.Object, "spec", "destination", "server")
		destinationName, _, _ := unstructured.NestedString(obj.Object, "spec", "destination", "name")
		if server == "" && destinationName != "" && destinationName != "in-cluster" {
			return fmt.Errorf("named Argo destination cannot be verified")
		}
		if server == "" || server == "https://kubernetes.default.svc" {
			target = entry.Target
		} else {
			var err error
			target, err = r.resolveServer(server)
			if err != nil {
				return err
			}
		}
		resources, _, _ := unstructured.NestedSlice(obj.Object, "status", "resources")
		for _, resource := range resources {
			m, ok := resource.(map[string]any)
			if !ok {
				continue
			}
			get := func(key string) string { v, _ := m[key].(string); return v }
			child := &unstructured.Unstructured{}
			child.SetGroupVersionKind(schema.GroupVersionKind{Group: get("group"), Version: get("version"), Kind: get("kind")})
			child.SetNamespace(get("namespace"))
			child.SetName(get("name"))
			objects = append(objects, child)
		}
	} else {
		target = entry.Target
		if _, found, _ := unstructured.NestedMap(obj.Object, "spec", "kubeConfig"); found {
			name, _, _ := unstructured.NestedString(obj.Object, "spec", "kubeConfig", "secretRef", "name")
			if name == "" {
				return fmt.Errorf("unsupported HelmRelease kubeconfig source")
			}
			key, _, _ := unstructured.NestedString(obj.Object, "spec", "kubeConfig", "secretRef", "key")
			if key == "" {
				key = "value"
			}
			source, err := r.targetClient(ctx, entry)
			if err != nil {
				return err
			}
			secret := &corev1.Secret{}
			if err := source.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: entry.Namespace, Name: name}, secret); err != nil {
				return err
			}
			cfg, err := clientcmd.RESTConfigFromKubeConfig(secret.Data[key])
			if err != nil {
				return err
			}
			target, err = r.resolveServer(cfg.Host)
			if err != nil {
				return err
			}
		}
		targetNS, _, _ := unstructured.NestedString(obj.Object, "spec", "targetNamespace")
		if targetNS == "" {
			targetNS = entry.Namespace
		}
		storageNS, _, _ := unstructured.NestedString(obj.Object, "spec", "storageNamespace")
		if storageNS == "" {
			storageNS = targetNS
		}
		name, _, _ := unstructured.NestedString(obj.Object, "spec", "releaseName")
		if name == "" {
			name = entry.Name
			if targetNS != entry.Namespace {
				name = targetNS + "-" + entry.Name
			}
			if len(name) > 53 {
				return fmt.Errorf("cannot infer shortened Helm release name; set spec.releaseName")
			}
		}
		cl, err := r.targetClient(ctx, ownership.Entry{Target: target})
		if err != nil {
			return err
		}
		helmName, helmNS = name, targetNS
		secrets := &corev1.SecretList{}
		if err := cl.List(ctx, secrets, ctrlruntimeclient.InNamespace(storageNS), ctrlruntimeclient.MatchingLabels{"owner": "helm", "name": name}); err != nil {
			return err
		}
		// Each revision can contain retained resources no longer in the latest
		// chart. Record the union rather than relying on the current profile.
		for _, secret := range secrets.Items {
			manifest, err := helmManifest(secret.Data["release"])
			if err != nil {
				return err
			}
			decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(manifest), 4096)
			for {
				child := &unstructured.Unstructured{}
				err := decoder.Decode(child)
				if err == io.EOF {
					break
				}
				if err != nil {
					return err
				}
				if child.GetKind() == "" {
					continue
				}
				if child.GetNamespace() == "" {
					mapping, err := cl.RESTMapper().RESTMapping(child.GroupVersionKind().GroupKind(), child.GroupVersionKind().Version)
					if err != nil {
						if meta.IsNoMatchError(err) {
							continue
						}
						return err
					}
					if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
						child.SetNamespace(targetNS)
					}
				}
				objects = append(objects, child)
			}
		}
	}
	cl, err := r.targetClient(ctx, ownership.Entry{Target: target})
	if err != nil {
		return err
	}
	for _, child := range objects {
		err := cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(child), child)
		if isGone(err) {
			continue
		}
		if err != nil {
			return err
		}
		// Chart inventories can contain shared/preexisting objects. Helm or Argo
		// must still identify the live object as belonging to this release.
		if entry.Kind == "HelmRelease" {
			annotations := child.GetAnnotations()
			if annotations["meta.helm.sh/release-name"] != helmName || annotations["meta.helm.sh/release-namespace"] != helmNS {
				continue
			}
		} else {
			tracking := child.GetAnnotations()["argocd.argoproj.io/tracking-id"]
			identity := entry.Name + ":" + child.GroupVersionKind().Group + "/" + child.GetKind() + ":" + child.GetNamespace() + "/" + child.GetName()
			if tracking != identity {
				continue
			}
		}
		e := childEntry(target, entry, child)
		if err := ownership.Record(ctx, r.runtime, pm, e); err != nil {
			return err
		}
		switch child.GetKind() {
		case "Certificate", "Cluster", "Etcd":
			if err := r.captureArtifacts(ctx, pm, e, child); err != nil {
				return err
			}
		case "RootShard", "Shard", "FrontProxy", "CacheServer", "Kubeconfig":
			if err := r.captureArtifacts(ctx, pm, e, child); err != nil {
				return err
			}
		}
	}
	return nil
}

func helmManifest(data []byte) (string, error) {
	decoded, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		return "", fmt.Errorf("decode Helm release: %w", err)
	}
	if len(decoded) >= 3 && bytes.Equal(decoded[:3], []byte{0x1f, 0x8b, 0x08}) {
		gz, err := gzip.NewReader(bytes.NewReader(decoded))
		if err != nil {
			return "", err
		}
		defer func() { _ = gz.Close() }()
		decoded, err = io.ReadAll(io.LimitReader(gz, 32<<20))
		if err != nil {
			return "", err
		}
	}
	var release struct {
		Manifest string `json:"manifest"`
	}
	if err := json.Unmarshal(decoded, &release); err != nil {
		return "", err
	}
	return release.Manifest, nil
}

func artifactProducer(kind string) bool {
	switch kind {
	case "Certificate", "Cluster", "Etcd", "RootShard", "Shard", "FrontProxy", "CacheServer", "Kubeconfig":
		return true
	default:
		return false
	}
}

func (r *Cleanup) captureArtifacts(ctx context.Context, pm *pmcorev1alpha1.PlatformMesh, e ownership.Entry, obj *unstructured.Unstructured) error {
	cl, err := r.targetClient(ctx, e)
	if err != nil {
		return err
	}
	// Record controller-generated children before Helm/Argo removes their
	// parents. In particular cert-manager Secrets are often deliberately left
	// without garbage-collection owner references. Volumes are never recorded:
	// they hold user data needed for backup and recovery.
	for _, kind := range []schema.GroupVersionKind{
		{Group: "cert-manager.io", Version: "v1", Kind: "Certificate"},
		{Group: "cert-manager.io", Version: "v1", Kind: "Issuer"},
		{Version: "v1", Kind: "Secret"},
	} {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(kind.GroupVersion().WithKind(kind.Kind + "List"))
		err := cl.List(ctx, list, ctrlruntimeclient.InNamespace(e.Namespace))
		if isGone(err) {
			continue
		}
		if err != nil {
			return err
		}
		for i := range list.Items {
			child := &list.Items[i]
			belongs := false
			if strings.HasPrefix(e.APIVersion, "operator.kcp.io/") {
				if child.GetKind() == "Secret" {
					input, _, _ := unstructured.NestedString(obj.Object, "spec", "certificates", "caSecretRef", "name")
					if input != "" && input == child.GetName() {
						continue
					}
				}
				if child.GetKind() == "Issuer" {
					input, _, _ := unstructured.NestedString(obj.Object, "spec", "certificates", "issuerRef", "name")
					if input != "" && input == child.GetName() {
						continue
					}
				}
				labels := map[string]string{"RootShard": "rootshard", "Shard": "shard", "FrontProxy": "front-proxy", "CacheServer": "cache-server", "Kubeconfig": "kubeconfig"}
				if suffix := labels[e.Kind]; suffix != "" {
					key := "operator.kcp.io/" + suffix
					secretLabel, _, _ := unstructured.NestedString(child.Object, "spec", "secretTemplate", "labels", key)
					belongs = child.GetLabels()[key] == e.Name || secretLabel == e.Name
				}
				if e.Kind == "Kubeconfig" && child.GetKind() == "Secret" {
					name, _, _ := unstructured.NestedString(obj.Object, "spec", "secretRef", "name")
					belongs = belongs || (name != "" && child.GetName() == name && len(child.GetOwnerReferences()) == 0 && child.GetAnnotations()["meta.helm.sh/release-name"] == "")
				}
			}
			for _, ref := range child.GetOwnerReferences() {
				belongs = belongs || ref.UID == e.UID
			}
			if e.Kind == "Cluster" && strings.HasPrefix(e.APIVersion, "postgresql.cnpg.io/") {
				belongs = belongs || child.GetLabels()["cnpg.io/cluster"] == e.Name
			}
			if e.Kind == "Certificate" && child.GetKind() == "Secret" {
				belongs = belongs || child.GetAnnotations()["cert-manager.io/certificate-name"] == e.Name
			}
			if !belongs {
				continue
			}
			next := childEntry(e.Target, e, child)
			if err := ownership.Record(ctx, r.runtime, pm, next); err != nil {
				return err
			}
			if child.GetKind() == "Certificate" {
				if err := r.captureArtifacts(ctx, pm, next, child); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
