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
	"encoding/json"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	fieldManager            = "pmctl"
	operatorCreatedSelector = "core.platform-mesh.io/operator-created=true"
)

// pauseHelmUpgrades stops the old operator so it cannot undo suspension, drains
// Helm actions, then stops helm-controller while target inputs are prepared.
// The operator chart starts the new operator; Helm stays stopped on failure.
func (o *Options) pauseHelmUpgrades(ctx context.Context, kube kubernetes.Interface) (int32, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", o.Kubeconfig)
	if err != nil {
		return 0, err
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return 0, err
	}
	releases := client.Resource(helmReleaseGVR).Namespace(namespace)
	list, err := releases.List(ctx, metav1.ListOptions{LabelSelector: operatorCreatedSelector})
	if err != nil {
		return 0, err
	}
	if _, err := o.stopController(ctx, kube, operatorChart); err != nil {
		return 0, err
	}
	suspended := map[string]int64{}
	for _, release := range list.Items {
		patched, err := releases.Patch(ctx, release.GetName(), types.MergePatchType, []byte(`{"spec":{"suspend":true}}`), metav1.PatchOptions{FieldManager: fieldManager})
		if err != nil {
			return 0, err
		}
		suspended[patched.GetName()] = suspendGeneration(&release, patched)
	}
	if err := o.poll(ctx, "Pausing component upgrades", func(ctx context.Context) (bool, string, error) {
		list, err := releases.List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, "", err
		}
		for _, release := range list.Items {
			if helmReleaseBusy(&release, suspended) {
				return false, "waiting for " + release.GetName(), nil
			}
		}
		return true, "", nil
	}); err != nil {
		return 0, err
	}
	return o.stopController(ctx, kube, "helm-controller")
}

// helmReleaseBusy reports whether helm-controller can still run a Helm action for
// a release. For a release that pauseHelmUpgrades suspended, the Reconciling
// condition is not a signal: helm-controller skips a suspended release and keeps
// the condition of its last reconcile, for example "Fulfilling prerequisites",
// while the release stays suspended. Instead, the reconcile that sees the
// suspension sets the observed generation to the generation of the suspend patch.
// helm-controller does not reconcile a release twice at the same time, so after
// that no Helm action runs while the release stays suspended.
func helmReleaseBusy(release *unstructured.Unstructured, suspended map[string]int64) bool {
	if generation, ok := suspended[release.GetName()]; ok {
		observed, _, _ := unstructured.NestedInt64(release.Object, "status", "observedGeneration")
		return observed < generation
	}
	status, _ := condition(release, "Reconciling")
	return status == string(metav1.ConditionTrue)
}

// suspendGeneration returns the observed generation that shows that helm-controller
// saw the suspension of a release, or 0 when there is nothing to wait for:
//   - The release was suspended before, so the patch did not change the generation
//     and no reconcile of the release can start a Helm action.
//   - helm-controller rejects the chart reference of the release before it can
//     start a Helm action, and it does not update the status then.
func suspendGeneration(before, patched *unstructured.Unstructured) int64 {
	if patched.GetGeneration() == before.GetGeneration() {
		return 0
	}
	_, hasChartRef, _ := unstructured.NestedMap(patched.Object, "spec", "chartRef")
	_, hasChart, _ := unstructured.NestedMap(patched.Object, "spec", "chart")
	if hasChartRef == hasChart {
		return 0
	}
	return patched.GetGeneration()
}

func (o *Options) resumeHelmUpgrades(ctx context.Context, kube kubernetes.Interface, replicas int32) error {
	cfg, err := clientcmd.BuildConfigFromFlags("", o.Kubeconfig)
	if err != nil {
		return err
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	releases := client.Resource(helmReleaseGVR).Namespace(namespace)
	list, err := releases.List(ctx, metav1.ListOptions{LabelSelector: operatorCreatedSelector})
	if err != nil {
		return err
	}
	for i := range list.Items {
		suspended, err := suspendedOnlyBy(&list.Items[i], fieldManager)
		if err != nil {
			return fmt.Errorf("reading the suspension of %s: %w", list.Items[i].GetName(), err)
		}
		if !suspended {
			continue
		}
		if _, err := releases.Patch(ctx, list.Items[i].GetName(), types.MergePatchType, []byte(`{"spec":{"suspend":null}}`), metav1.PatchOptions{FieldManager: fieldManager}); err != nil {
			return err
		}
	}
	deployments := kube.AppsV1().Deployments(namespace)
	scale, err := deployments.GetScale(ctx, "helm-controller", metav1.GetOptions{})
	if err != nil {
		return err
	}
	scale.Spec.Replicas = replicas
	_, err = deployments.UpdateScale(ctx, scale.Name, scale, metav1.UpdateOptions{})
	return err
}

func suspendedOnlyBy(release *unstructured.Unstructured, manager string) (bool, error) {
	suspended, _, err := unstructured.NestedBool(release.Object, "spec", "suspend")
	if err != nil || !suspended {
		return false, err
	}
	owned := false
	for _, entry := range release.GetManagedFields() {
		if entry.FieldsV1 == nil {
			continue
		}
		var fields map[string]map[string]json.RawMessage
		if err := json.Unmarshal(entry.FieldsV1.GetRawBytes(), &fields); err != nil {
			return false, err
		}
		if _, owns := fields["f:spec"]["f:suspend"]; !owns {
			continue
		}
		if entry.Manager != manager {
			return false, nil
		}
		owned = true
	}
	return owned, nil
}

func (o *Options) stopController(ctx context.Context, kube kubernetes.Interface, name string) (int32, error) {
	deployments := kube.AppsV1().Deployments(namespace)
	deployment, err := deployments.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return 0, err
	}
	scale, err := deployments.GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return 0, err
	}
	replicas := scale.Spec.Replicas
	scale.Spec.Replicas = 0
	if _, err := deployments.UpdateScale(ctx, name, scale, metav1.UpdateOptions{}); err != nil {
		return 0, err
	}
	err = o.poll(ctx, "Stopping "+name, func(ctx context.Context) (bool, string, error) {
		pods, err := kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: metav1.FormatLabelSelector(deployment.Spec.Selector)})
		return err == nil && len(pods.Items) == 0, "waiting for controller pods to terminate", err
	})
	return replicas, err
}

// waitUpgradeSources waits for the release's charts and image values while
// helm-controller is stopped. Platform Mesh charts share the release version;
// externally built components can keep their own versions.
func (o *Options) waitUpgradeSources(ctx context.Context, previousVersion string) error {
	cfg, err := clientcmd.BuildConfigFromFlags("", o.Kubeconfig)
	if err != nil {
		return err
	}
	client, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	resourceGVR := schema.GroupVersionResource{Group: "delivery.ocm.software", Version: "v1alpha1", Resource: "resources"}
	return o.poll(ctx, "Preparing component upgrades", func(ctx context.Context) (bool, string, error) {
		component, err := client.Resource(componentGVR).Namespace(namespace).Get(ctx, "platform-mesh", metav1.GetOptions{})
		if err != nil {
			return false, "", err
		}
		componentVersion, _, err := unstructured.NestedString(component.Object, "status", "component", "version")
		if err != nil {
			return false, "", fmt.Errorf("reading OCM component version: %w", err)
		}
		if componentVersion != o.Version {
			return false, "waiting for OCM component", nil
		}
		list, err := client.Resource(resourceGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, "", err
		}
		for i := range list.Items {
			ready, detail, err := checkUpgradeResource(ctx, client, &list.Items[i], o.Version, previousVersion)
			if err != nil || !ready {
				return false, detail, err
			}
		}
		return true, "", nil
	})
}

// checkUpgradeResource reports whether a resource blocks the upgrade.
// Unrelated artifacts and resources without a HelmRelease do not block it.
func checkUpgradeResource(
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
		return checkUpgradeChart(ctx, sources, release, releaseName, resourceVersion)
	case "image":
		matched, err := upgradeImageMatches(resource, release)
		if err != nil {
			return false, "", fmt.Errorf("reading image value for %s: %w", releaseName, err)
		}
		if !matched {
			return false, "waiting for image injection for " + releaseName, nil
		}
	}
	return true, "", nil
}

func checkUpgradeChart(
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

type upgradeImage struct {
	Registry   string `json:"registry"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Digest     string `json:"digest"`
}

// Compare coordinates as well as tags: relocated external images can keep
// their tags, and an old digest would override an otherwise matching tag.
func upgradeImageMatches(resource, release *unstructured.Unstructured) (bool, error) {
	additional, _, err := unstructured.NestedMap(resource.Object, "status", "additional")
	if err != nil {
		return false, err
	}
	var expected upgradeImage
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
	var actual upgradeImage
	if parent != nil {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(parent, &actual); err != nil {
			return false, err
		}
	}
	actual.Tag, _, err = unstructured.NestedString(release.Object, fields...)
	return expected.Tag != "" && actual == expected, err
}
