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
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// rolledOut reports whether every chart and image of the release is in place
// and every HelmRelease has deployed its chart. Platform Mesh charts share the
// release version; externally built components can keep their own versions.
func rolledOut(ctx context.Context, client dynamic.Interface, targetVersion, previousVersion string) (done bool, detail string, err error) {
	resourceGVR := schema.GroupVersionResource{Group: "delivery.ocm.software", Version: "v1alpha1", Resource: "resources"}
	list, err := client.Resource(resourceGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, "", err
	}
	for i := range list.Items {
		ready, detail, err := checkResource(ctx, client, &list.Items[i], targetVersion, previousVersion)
		if err != nil || !ready {
			return false, detail, err
		}
	}
	return true, "", nil
}

// checkResource reports whether a resource and the HelmRelease it belongs to
// are rolled out. Unrelated artifacts and resources without a HelmRelease are.
func checkResource(
	ctx context.Context,
	client dynamic.Interface,
	resource *unstructured.Unstructured,
	targetVersion, previousVersion string,
) (ready bool, detail string, err error) {
	artifact := resource.GetAnnotations()["artifact"]
	if artifact == "" {
		artifact = resource.GetLabels()["artifact"]
	}
	if artifact != "chart" && artifact != "image" {
		return true, "", nil
	}

	releaseName := resource.GetAnnotations()["for"]
	if releaseName == "" {
		releaseName = strings.TrimSuffix(resource.GetName(), "-"+artifact)
	}
	releaseNamespace := namespace
	if ns, name, found := strings.Cut(releaseName, "/"); found {
		releaseNamespace, releaseName = ns, name
	}
	release, err := client.Resource(helmReleaseGVR).Namespace(releaseNamespace).Get(ctx, releaseName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, "", nil
	}
	if err != nil {
		return false, "", err
	}

	componentName, _, err := unstructured.NestedString(resource.Object, "status", "component", "component")
	if err != nil {
		return false, "", fmt.Errorf("reading component name for %s: %w", resource.GetName(), err)
	}
	componentVersion, _, err := unstructured.NestedString(resource.Object, "status", "component", "version")
	if err != nil {
		return false, "", fmt.Errorf("reading component version for %s: %w", resource.GetName(), err)
	}
	resourceStatus, _ := condition(resource, "Ready")
	if resourceStatus != string(metav1.ConditionTrue) {
		return false, "waiting for " + resource.GetName(), nil
	}
	platformMeshChart := strings.HasPrefix(componentName, "github.com/platform-mesh/helm-charts/")
	if platformMeshChart && componentVersion != targetVersion {
		return false, "waiting for " + resource.GetName(), nil
	}
	// Retain the existing heuristic for resources still reporting the old release.
	stillAtPreviousComponentVersion := targetVersion != previousVersion && componentVersion == previousVersion
	if stillAtPreviousComponentVersion {
		return false, "waiting for " + resource.GetName(), nil
	}
	resourceVersion, _, err := unstructured.NestedString(resource.Object, "status", "resource", "version")
	if err != nil {
		return false, "", fmt.Errorf("reading resource version for %s: %w", resource.GetName(), err)
	}

	switch artifact {
	case "chart":
		ociRepositoryGVR := schema.GroupVersionResource{Group: "source.toolkit.fluxcd.io", Version: "v1", Resource: "ocirepositories"}
		sources := client.Resource(ociRepositoryGVR).Namespace(releaseNamespace)
		ready, detail, err := checkChartSource(ctx, sources, release, releaseName, resourceVersion)
		if err != nil || !ready {
			return ready, detail, err
		}
		if detail := releasePending(release, resourceVersion); detail != "" {
			return false, releaseName + ": " + detail, nil
		}
	case "image":
		matched, err := imageInjected(resource, release)
		if err != nil {
			return false, "", fmt.Errorf("reading image value for %s: %w", releaseName, err)
		}
		if !matched {
			return false, "waiting for image injection for " + releaseName, nil
		}
	}
	return true, "", nil
}

func checkChartSource(
	ctx context.Context,
	sources dynamic.ResourceInterface,
	release *unstructured.Unstructured,
	releaseName, expectedVersion string,
) (ready bool, detail string, err error) {
	sourceName, _, err := unstructured.NestedString(release.Object, "spec", "chartRef", "name")
	if err != nil {
		return false, "", fmt.Errorf("reading chart source for %s: %w", releaseName, err)
	}
	if sourceName == "" {
		// Inline chart sources pin the version alongside values; Flux
		// waits for the matching HelmChart before applying them.
		chartVersion, _, err := unstructured.NestedString(release.Object, "spec", "chart", "spec", "version")
		if err != nil {
			return false, "", fmt.Errorf("reading chart version for %s: %w", releaseName, err)
		}
		if chartVersion != expectedVersion {
			return false, "waiting for chart version for " + releaseName, nil
		}
		return true, "", nil
	}

	source, err := sources.Get(ctx, sourceName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, "waiting for chart source " + sourceName, nil
	}
	if err != nil {
		return false, "", err
	}
	artifactRevision, _, err := unstructured.NestedString(source.Object, "status", "artifact", "revision")
	if err != nil {
		return false, "", fmt.Errorf("reading chart artifact revision for %s: %w", sourceName, err)
	}
	artifactVersion, _, _ := strings.Cut(artifactRevision, "@")
	observedGeneration, _, err := unstructured.NestedInt64(source.Object, "status", "observedGeneration")
	if err != nil {
		return false, "", fmt.Errorf("reading observed generation for %s: %w", sourceName, err)
	}
	sourceStatus, _ := condition(source, "Ready")
	if artifactVersion != expectedVersion {
		return false, "waiting for chart source " + sourceName, nil
	}
	if observedGeneration != source.GetGeneration() {
		return false, "waiting for chart source " + sourceName, nil
	}
	if sourceStatus != string(metav1.ConditionTrue) {
		return false, "waiting for chart source " + sourceName, nil
	}
	return true, "", nil
}

func releasePending(release *unstructured.Unstructured, chartVersion string) string {
	if suspended, _, _ := unstructured.NestedBool(release.Object, "spec", "suspend"); suspended {
		return "suspended"
	}
	history, _, _ := unstructured.NestedSlice(release.Object, "status", "history")
	deployed := ""
	if len(history) > 0 {
		if latest, ok := history[0].(map[string]any); ok {
			deployed, _ = latest["chartVersion"].(string)
			deployed, _, _ = strings.Cut(deployed, "+")
		}
	}
	status, message := condition(release, "Ready")
	if deployed != chartVersion {
		return fmt.Sprintf("chart at %q: %s", deployed, message)
	}
	observed, _, _ := unstructured.NestedInt64(release.Object, "status", "observedGeneration")
	if status != string(metav1.ConditionTrue) || observed != release.GetGeneration() {
		return message
	}
	return ""
}

type injectedImage struct {
	Registry   string `json:"registry"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// Compare coordinates as well as tags: relocated external images can keep
// their tags, and an old digest would override an otherwise matching tag.
func imageInjected(resource, release *unstructured.Unstructured) (bool, error) {
	additional, _, err := unstructured.NestedMap(resource.Object, "status", "additional")
	if err != nil {
		return false, err
	}
	var expected injectedImage
	if additional != nil {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(additional, &expected); err != nil {
			return false, err
		}
	}
	if expected.Tag == "" {
		expected.Tag, _, err = unstructured.NestedString(resource.Object, "status", "resource", "version")
		if err != nil {
			return false, err
		}
	}
	if expected.Registry == "" || expected.Repository == "" {
		expected.Registry, expected.Repository, expected.Digest = "", "", ""
	} else if resource.GetAnnotations()["image-ref"] == "combined" {
		expected.Repository = expected.Registry + "/" + expected.Repository
		expected.Registry, expected.Digest = "", ""
	}
	path := resource.GetAnnotations()["path"]
	if path == "" {
		path = "image.tag"
	}
	fields := append([]string{"spec", "values"}, strings.Split(path, ".")...)
	parent, _, err := unstructured.NestedMap(release.Object, fields[:len(fields)-1]...)
	if err != nil {
		return false, err
	}
	var actual injectedImage
	if parent != nil {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(parent, &actual); err != nil {
			return false, err
		}
	}
	actual.Tag, _, err = unstructured.NestedString(release.Object, fields...)
	return expected.Tag != "" && actual == expected, err
}
