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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// A HelmRelease has three inputs: the chart, the values, and the image
// coordinates inside the values. Flux upgrades a release whenever any of them
// changes, so writing them separately lets helm-controller upgrade with a set
// that belongs to no release (the values of the new release and the chart of
// the old one), see platform-mesh#894.
//
// The operator therefore writes all three in one apply, and only once every
// OCM Resource feeding the release has been resolved against the target
// release, the version the Component resolved to:
//
//   - the chart is pinned: chartRef names an OCIRepository per chart version
//     (PinnedOCIRepositoryName), which ResourceSubroutine creates and never
//     moves, so a new chart reaches Flux only through the HelmRelease;
//   - image coordinates are read from the image Resources' status
//     (ImageValues), not patched in by ResourceSubroutine;
//   - every rendered Resource carries the target release as an additional
//     status field (ReleaseFenceField). A Resource that reports it back was
//     reconciled after the Component had resolved the target release, so its
//     status belongs to that release.

const (
	// ReleaseAnnotation records on a HelmRelease the release its inputs were written for.
	ReleaseAnnotation = "platform-mesh.io/release"
	// ChartForLabel marks a pinned OCIRepository with the HelmRelease it serves.
	ChartForLabel = "platform-mesh.io/chart-for"
	// ReleaseFenceField is the additional status field every rendered OCM
	// Resource reports the target release in.
	ReleaseFenceField = "releaseFence"
)

var (
	ocmComponentGVK  = schema.GroupVersionKind{Group: "delivery.ocm.software", Version: "v1alpha1", Kind: "Component"}
	ocmResourceGVK   = schema.GroupVersionKind{Group: "delivery.ocm.software", Version: "v1alpha1", Kind: "Resource"}
	ociRepositoryGVK = schema.GroupVersionKind{Group: "source.toolkit.fluxcd.io", Version: "v1", Kind: "OCIRepository"}
)

// ResourceMetadataValue returns an OCM Resource's mapping setting: the
// annotation, or for compatibility the label, of that key.
func ResourceMetadataValue(obj *unstructured.Unstructured, key string) string {
	if value := obj.GetAnnotations()[key]; value != "" {
		return value
	}
	return obj.GetLabels()[key]
}

// TrimResourceSuffixes drops the -image or -chart suffix of a Resource name.
func TrimResourceSuffixes(name string) string {
	if trimmed, ok := strings.CutSuffix(name, "-image"); ok {
		return trimmed
	}
	if trimmed, ok := strings.CutSuffix(name, "-chart"); ok {
		return trimmed
	}
	return name
}

// ResourceTarget returns the HelmRelease (or Application) an OCM Resource feeds:
// the "for" setting, either "name" or "namespace/name", or else the Resource
// name without its suffix.
func ResourceTarget(obj *unstructured.Unstructured) (name, namespace string) {
	forVal := ResourceMetadataValue(obj, "for")
	if forVal == "" {
		return TrimResourceSuffixes(obj.GetName()), obj.GetNamespace()
	}
	if parts := strings.Split(forVal, "/"); len(parts) == 2 {
		return parts[1], parts[0]
	}
	return forVal, obj.GetNamespace()
}

// PinnedOCIRepositoryName names the OCIRepository serving one chart version
// of a HelmRelease. ResourceSubroutine creates it from the chart Resource and
// DeploymentSubroutine points the HelmRelease at it, both from the same status.
func PinnedOCIRepositoryName(release string, chart *unstructured.Unstructured) (string, error) {
	version, _, _ := unstructured.NestedString(chart.Object, "status", "resource", "version")
	ref, _, _ := unstructured.NestedString(chart.Object, "status", "resource", "access", "imageReference")
	if version == "" || ref == "" {
		return "", fmt.Errorf("chart Resource %s/%s has no resolved version or imageReference", chart.GetNamespace(), chart.GetName())
	}
	sum := sha256.Sum256([]byte(ref + "\x00" + version))
	return release + "-" + hex.EncodeToString(sum[:])[:10], nil
}

// ImageValue is one value an image Resource sets in its HelmRelease's
// values. An empty Value removes the field.
type ImageValue struct {
	Path  []string
	Value string
}

// ImageValues returns what an image Resource sets in the values of the
// release it feeds: the tag at the configured path ("image.tag" by default)
// and, with localized coordinates in status.additional, the registry,
// repository and digest next to it. Coordinates the Resource does not report
// are returned empty, so a digest of an earlier image does not pin the old one.
func ImageValues(obj *unstructured.Unstructured) ([]ImageValue, error) {
	tagPath := splitOr(ResourceMetadataValue(obj, "path"), "image.tag")
	versionPath := splitOr(ResourceMetadataValue(obj, "version-path"), "status.resource.version")

	version, _, _ := unstructured.NestedString(obj.Object, versionPath...)
	if version == "" {
		return nil, fmt.Errorf("resource %s/%s has no version at %v", obj.GetNamespace(), obj.GetName(), versionPath)
	}
	additional := func(field string) string {
		value, _, _ := unstructured.NestedString(obj.Object, "status", "additional", field)
		return value
	}
	tag := version
	if localized := additional("tag"); localized != "" {
		tag = localized
	}
	values := []ImageValue{{Path: tagPath, Value: tag}}

	leaf := tagPath[len(tagPath)-1]
	coordinates := []string{"registry", "repository", "digest"}
	// A path leaf that is itself a coordinate holds the tag; set nothing else.
	if slices.Contains(coordinates, leaf) {
		return values, nil
	}
	registry, repository := additional("registry"), additional("repository")
	set := map[string]string{}
	if registry != "" && repository != "" {
		if ResourceMetadataValue(obj, "image-ref") == "combined" {
			// Charts that take one host-qualified repository only.
			set["repository"] = registry + "/" + repository
		} else {
			set["registry"] = registry
			set["repository"] = repository
			set["digest"] = additional("digest")
		}
	}
	parent := tagPath[:len(tagPath)-1]
	for _, coordinate := range coordinates {
		values = append(values, ImageValue{Path: append(slices.Clone(parent), coordinate), Value: set[coordinate]})
	}
	return values, nil
}

func splitOr(path, fallback string) []string {
	if path == "" {
		path = fallback
	}
	return strings.Split(path, ".")
}

// targetRelease returns the release the OCM Component resolved, or "" while it
// has not resolved the version it is set to. Without OCM configuration there
// is nothing to wait for and enabled is false.
func targetRelease(ctx context.Context, c ctrlruntimeclient.Client, inst *pmcorev1alpha1.PlatformMesh) (release string, enabled bool, err error) {
	if inst.Spec.OCM == nil || inst.Spec.OCM.Component == nil || inst.Spec.OCM.Component.Name == "" {
		return "", false, nil
	}
	component := &unstructured.Unstructured{}
	component.SetGroupVersionKind(ocmComponentGVK)
	key := ctrlruntimeclient.ObjectKey{Namespace: inst.Namespace, Name: inst.Spec.OCM.Component.Name}
	if err := c.Get(ctx, key, component); err != nil {
		if apierrors.IsNotFound(err) {
			return "", true, nil
		}
		return "", true, errors.Wrap(err, "Failed to get OCM Component %s", key)
	}
	if !resolvedCurrentGeneration(component) {
		return "", true, nil
	}
	version, _, _ := unstructured.NestedString(component.Object, "status", "component", "version")
	return version, true, nil
}

// resolvedCurrentGeneration reports whether an OCM object is Ready for its current spec.
func resolvedCurrentGeneration(obj *unstructured.Unstructured) bool {
	observed, _, _ := unstructured.NestedInt64(obj.Object, "status", "observedGeneration")
	return observed == obj.GetGeneration() && matchesConditionWithStatus(obj, "Ready", "True")
}

// stampReleaseFence adds the target release to an OCM Resource's additional
// status fields, as a CEL string literal the OCM controller reports back.
func stampReleaseFence(obj *unstructured.Unstructured, release string) error {
	if release == "" || obj.GetAPIVersion() != ocmResourceGVK.GroupVersion().String() || obj.GetKind() != ocmResourceGVK.Kind {
		return nil
	}
	return unstructured.SetNestedField(obj.Object, "'"+release+"'", "spec", "additionalStatusFields", ReleaseFenceField)
}

// releaseInputs are the OCM Resources that feed one HelmRelease.
type releaseInputs struct {
	chart  *unstructured.Unstructured
	images []*unstructured.Unstructured
}

// rolloutGate decides, per HelmRelease, whether all of its inputs belong to
// the target release, and writes them into the HelmRelease when they do.
type rolloutGate struct {
	release string
	inputs  map[string]*releaseInputs
	// pending are the HelmReleases held back, with the reason.
	pending map[string]string
	// pinned are the OCIRepositories the applied HelmReleases point at, by HelmRelease key.
	pinned map[string]string
	// warnings are logged once per reconcile.
	warnings []string
}

// newRolloutGate indexes the Resources rendered in this reconcile (rendered
// holds "namespace/name" keys) by the HelmRelease they feed. Resources left
// over from earlier releases are ignored: nothing updates their fence.
func newRolloutGate(ctx context.Context, c ctrlruntimeclient.Client, namespace, release string, rendered map[string]struct{}) (*rolloutGate, error) {
	gate := &rolloutGate{
		release: release,
		inputs:  map[string]*releaseInputs{},
		pending: map[string]string{},
		pinned:  map[string]string{},
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(ocmResourceGVK.GroupVersion().WithKind(ocmResourceGVK.Kind + "List"))
	if err := c.List(ctx, list, ctrlruntimeclient.InNamespace(namespace)); err != nil {
		return nil, errors.Wrap(err, "Failed to list OCM Resources in %s", namespace)
	}
	for i := range list.Items {
		res := &list.Items[i]
		if _, ok := rendered[helmReleaseKey(res.GetNamespace(), res.GetName())]; !ok {
			continue
		}
		name, ns := ResourceTarget(res)
		key := helmReleaseKey(ns, name)
		in := gate.inputs[key]
		if in == nil {
			in = &releaseInputs{}
			gate.inputs[key] = in
		}
		switch ResourceMetadataValue(res, "artifact") {
		case "chart":
			in.chart = res
		case "image":
			in.images = append(in.images, res)
		}
	}
	return gate, nil
}

// fresh reports why a Resource does not yet belong to the target release, or "".
func (g *rolloutGate) fresh(res *unstructured.Unstructured) string {
	if !resolvedCurrentGeneration(res) {
		return fmt.Sprintf("Resource %s not resolved", res.GetName())
	}
	fence, _, _ := unstructured.NestedString(res.Object, "status", "additional", ReleaseFenceField)
	if fence != g.release {
		return fmt.Sprintf("Resource %s not resolved for release %s", res.GetName(), g.release)
	}
	return ""
}

// prepare writes chart, image coordinates and release into a rendered
// HelmRelease. It returns false, and records why, when an input does not
// belong to the target release yet: the HelmRelease must then not be applied,
// so the deployed release keeps its matching set.
func (g *rolloutGate) prepare(obj *unstructured.Unstructured) (bool, error) {
	key := helmReleaseKey(obj.GetNamespace(), obj.GetName())
	in := g.inputs[key]
	if in == nil || in.chart == nil {
		// Its chart source is created and versioned from a chart Resource only;
		// without one the release would point at a source nothing updates.
		if source := chartSourceKind(obj); source == ociRepositoryGVK.Kind || source == "HelmRepository" {
			g.pending[key] = "no chart Resource feeds this release"
			return false, nil
		}
		if in == nil {
			// Not fed by OCM: nothing to order.
			return true, nil
		}
	}
	if g.release == "" {
		g.pending[key] = "OCM Component has not resolved its version"
		return false, nil
	}
	inputs := in.images
	if in.chart != nil {
		inputs = append([]*unstructured.Unstructured{in.chart}, inputs...)
	}
	for _, res := range inputs {
		if reason := g.fresh(res); reason != "" {
			g.pending[key] = reason
			return false, nil
		}
	}

	if in.chart != nil {
		if err := g.setChart(obj, in.chart); err != nil {
			return false, err
		}
	}
	// Resources in name order, so overlapping paths resolve the same way every time.
	images := slices.Clone(in.images)
	sort.Slice(images, func(i, j int) bool { return images[i].GetName() < images[j].GetName() })
	for _, res := range images {
		values, err := ImageValues(res)
		if err != nil {
			return false, err
		}
		for _, v := range values {
			path := append([]string{"spec", "values"}, v.Path...)
			if v.Value == "" {
				unstructured.RemoveNestedField(obj.Object, path...)
				continue
			}
			if err := unstructured.SetNestedField(obj.Object, v.Value, path...); err != nil {
				return false, errors.Wrap(err, "Failed to set %s of HelmRelease %s", strings.Join(v.Path, "."), key)
			}
		}
	}

	// The operator no longer suspends releases to wait for their image: it
	// does not apply them until it has the image. An explicit suspend is kept,
	// except one an image Resource still lifts the deprecated way
	// (unsuspend: "true"): its image is resolved by now, which is when
	// ResourceSubroutine used to clear it. A suspend the template does not
	// render is left out: the apply forces ownership, so writing it would
	// resume a release suspended by hand.
	suspend, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend")
	if suspend && slices.ContainsFunc(in.images, func(res *unstructured.Unstructured) bool {
		return ResourceMetadataValue(res, "unsuspend") == "true"
	}) {
		_ = unstructured.SetNestedField(obj.Object, false, "spec", "suspend")
		g.warnings = append(g.warnings, fmt.Sprintf("HelmRelease %s: the unsuspend annotation is deprecated; drop suspend: true from the service configuration, the operator applies a release only once its image is resolved", key))
	}
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[ReleaseAnnotation] = g.release
	obj.SetAnnotations(annotations)
	return true, nil
}

// setChart points a HelmRelease at the chart its chart Resource resolved.
func (g *rolloutGate) setChart(obj *unstructured.Unstructured, chart *unstructured.Unstructured) error {
	key := helmReleaseKey(obj.GetNamespace(), obj.GetName())
	switch ResourceMetadataValue(chart, "repo") {
	case "oci":
		kind, _, _ := unstructured.NestedString(obj.Object, "spec", "chartRef", "kind")
		if kind != ociRepositoryGVK.Kind {
			return nil
		}
		name, err := PinnedOCIRepositoryName(obj.GetName(), chart)
		if err != nil {
			return err
		}
		if err := unstructured.SetNestedField(obj.Object, name, "spec", "chartRef", "name"); err != nil {
			return err
		}
		g.pinned[key] = name
	case "helm":
		version, _, _ := unstructured.NestedString(chart.Object, "status", "resource", "version")
		if version == "" {
			return fmt.Errorf("chart Resource %s has no version", chart.GetName())
		}
		if err := unstructured.SetNestedField(obj.Object, version, "spec", "chart", "spec", "version"); err != nil {
			return err
		}
	}
	// git: GitRepository follows the commit; nothing in the HelmRelease names it.
	return nil
}

// chartSourceKind returns the kind of the source a HelmRelease takes its chart from.
func chartSourceKind(obj *unstructured.Unstructured) string {
	if kind, _, _ := unstructured.NestedString(obj.Object, "spec", "chartRef", "kind"); kind != "" {
		return kind
	}
	kind, _, _ := unstructured.NestedString(obj.Object, "spec", "chart", "spec", "sourceRef", "kind")
	return kind
}

// pendingMessage summarizes the held-back HelmReleases.
func (g *rolloutGate) pendingMessage() string {
	keys := make([]string, 0, len(g.pending))
	for key := range g.pending {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+": "+g.pending[key])
	}
	return "Waiting for the inputs of the target release: " + strings.Join(parts, "; ")
}

// pruneChartRepositories deletes the OCIRepositories of a HelmRelease it no
// longer points at: pinned ones of other chart versions, and the unpinned one
// of operators before pinning, named like the HelmRelease.
func pruneChartRepositories(ctx context.Context, c ctrlruntimeclient.Client, namespace, release, keep string, log *logger.Logger) error {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(ociRepositoryGVK.GroupVersion().WithKind(ociRepositoryGVK.Kind + "List"))
	if err := c.List(ctx, list, ctrlruntimeclient.InNamespace(namespace), ctrlruntimeclient.MatchingLabels{ChartForLabel: release}); err != nil {
		return errors.Wrap(err, "Failed to list OCIRepositories of %s", release)
	}
	stale := make([]*unstructured.Unstructured, 0, len(list.Items)+1)
	for i := range list.Items {
		if list.Items[i].GetName() != keep {
			stale = append(stale, &list.Items[i])
		}
	}
	legacy := &unstructured.Unstructured{}
	legacy.SetGroupVersionKind(ociRepositoryGVK)
	switch err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: namespace, Name: release}, legacy); {
	case err == nil:
		if _, pinned := legacy.GetLabels()[ChartForLabel]; !pinned && legacy.GetName() != keep {
			stale = append(stale, legacy)
		}
	case !apierrors.IsNotFound(err):
		return errors.Wrap(err, "Failed to get OCIRepository %s/%s", namespace, release)
	}
	for _, repo := range stale {
		if err := c.Delete(ctx, repo); err != nil && !apierrors.IsNotFound(err) {
			return errors.Wrap(err, "Failed to delete OCIRepository %s/%s", namespace, repo.GetName())
		}
		log.Info().Str("ociRepository", repo.GetName()).Str("helmRelease", release).Msg("Deleted OCIRepository the HelmRelease no longer uses")
	}
	return nil
}
