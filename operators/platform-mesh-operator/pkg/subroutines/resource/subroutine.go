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

package resource

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"
	"go.platform-mesh.io/platform-mesh-operator/internal/metrics"
	"go.platform-mesh.io/platform-mesh-operator/internal/ociref"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines"
	subroutineslib "go.platform-mesh.io/subroutines"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const requeueShort = 5 * time.Second

var ociRepoGvk = schema.GroupVersionKind{
	Group:   "source.toolkit.fluxcd.io",
	Version: "v1",
	Kind:    "OCIRepository",
}

var gitRepoGvk = schema.GroupVersionKind{
	Group:   "source.toolkit.fluxcd.io",
	Version: "v1",
	Kind:    "GitRepository",
}

var helmRepoGvk = schema.GroupVersionKind{
	Group:   "source.toolkit.fluxcd.io",
	Version: "v1",
	Kind:    "HelmRepository",
}

var helmReleaseGvk = schema.GroupVersionKind{
	Group:   "helm.toolkit.fluxcd.io",
	Version: "v2",
	Kind:    "HelmRelease",
}

var argocdApplicationGvk = schema.GroupVersionKind{
	Group:   "argoproj.io",
	Version: "v1alpha1",
	Kind:    "Application",
}

var resourceFieldManager = "platform-mesh-resource"

type ResourceSubroutine struct {
	client            ctrlruntimeclient.Client // infra client for creating FluxCD resources
	cfg               *config.OperatorConfig
	imageVersionStore *subroutines.ImageVersionStore
}

func NewResourceSubroutine(client ctrlruntimeclient.Client, cfg *config.OperatorConfig, imageVersionStore *subroutines.ImageVersionStore) *ResourceSubroutine {
	return &ResourceSubroutine{client: client, cfg: cfg, imageVersionStore: imageVersionStore}
}

func (r *ResourceSubroutine) GetName() string {
	return "ResourceSubroutine"
}

func (r *ResourceSubroutine) Finalize(_ context.Context, _ ctrlruntimeclient.Object) (subroutineslib.Result, error) {
	return subroutineslib.OK(), nil
}

func (r *ResourceSubroutine) Finalizers(_ ctrlruntimeclient.Object) []string { // coverage-ignore
	return []string{}
}

func (r *ResourceSubroutine) Process(ctx context.Context, runtimeObj ctrlruntimeclient.Object) (res subroutineslib.Result, err error) {
	start := time.Now()
	defer func() {
		labelResult := "success"
		if err != nil {
			labelResult = "error"
		}
		metrics.SubroutineTotal.WithLabelValues(r.GetName(), labelResult).Inc()
		metrics.SubroutineDuration.WithLabelValues(r.GetName()).Observe(time.Since(start).Seconds())
	}()
	inst := runtimeObj.(*unstructured.Unstructured)
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("name", r.GetName())

	deploymentTech := r.cfg.Infra.GetDeploymentTechnology()
	log.Debug().Str("deploymentTechnology", deploymentTech).Str("resource", inst.GetName()).Str("namespace", inst.GetNamespace()).Msg("Checking deployment technology for Resource")

	repo := subroutines.ResourceMetadataValue(inst, "repo")
	artifact := subroutines.ResourceMetadataValue(inst, "artifact")

	if deploymentTech == "argocd" {
		// argocd logic
		switch artifact {
		case "chart":
			log.Debug().Msg("Update ArgoCD Application targetRevision and repoURL for chart artifact")
			result, err := r.updateArgoCDApplication(ctx, inst, log)
			if err != nil {
				return result, err
			}
		case "image":
			log.Debug().Msg("Update ArgoCD Application Helm values (image.tag) for image artifact")
			result, err := r.updateArgoCDApplicationHelmValues(ctx, inst, log)
			if err != nil {
				return result, err
			}
		default:
			log.Warn().Str("artifact", artifact).Msg("ArgoCD is enabled but artifact is not 'chart' or 'image', skipping")
		}
		return subroutineslib.OK(), nil
	}

	// fluxcd logic
	if repo == "oci" && artifact == "chart" {
		log.Debug().Msg("Create/Update OCI Repo")
		result, err := r.updateOciRepo(ctx, inst, log)
		if err != nil {
			return result, err
		}
		if !result.IsContinue() {
			return result, nil
		}
	}
	if repo == "git" && artifact == "chart" {
		log.Debug().Msg("Create/Update Git Repo")
		result, err := r.updateGitRepo(ctx, inst, log)
		if err != nil {
			return result, err
		}
		if !result.IsContinue() {
			return result, nil
		}
	}
	if repo == "helm" && artifact == "chart" {
		log.Debug().Msg("Create/Update Flux Helm Repository Repo")
		result, err := r.updateHelmRepository(ctx, inst, log)
		if err != nil {
			return result, err
		}
		if !result.IsContinue() {
			return result, nil
		}
	}
	// The chart version of a HelmRepository chart and the image coordinates are
	// written into the HelmRelease by DeploymentSubroutine, together with the
	// values, once every input of the release is resolved (see
	// subroutines/rollout.go). Writing them here, one Resource at a time, let
	// Flux upgrade with a mixed set.
	return subroutineslib.OK(), nil
}

func (r *ResourceSubroutine) updateArgoCDApplication(ctx context.Context, inst *unstructured.Unstructured, log *logger.Logger) (subroutineslib.Result, error) {
	repoURL, targetRevision, chartType, err := r.resolveArgoCDSource(inst)
	if err != nil {
		log.Info().Err(err).Msg("Failed to resolve ArgoCD source")
		return subroutineslib.OK(), err
	}
	log.Debug().Str("repoURL", repoURL).Str("targetRevision", targetRevision).Str("type", chartType).Msg("Resolved ArgoCD source")

	appNamespace := inst.GetNamespace()
	appName := subroutines.TrimResourceSuffixes(inst.GetName())
	existingApp := &unstructured.Unstructured{}
	existingApp.SetGroupVersionKind(argocdApplicationGvk)
	if err := r.client.Get(ctx, ctrlruntimeclient.ObjectKey{Name: appName, Namespace: appNamespace}, existingApp); err != nil {
		log.Info().Err(err).Str("namespace", appNamespace).Msg("Application not found, waiting for DeploymentSubroutine to create it")
		return subroutineslib.OK(), fmt.Errorf("application %s/%s not found", appNamespace, appName)
	}

	currentRevision, _, _ := unstructured.NestedString(existingApp.Object, "spec", "source", "targetRevision")
	currentRepoURL, _, _ := unstructured.NestedString(existingApp.Object, "spec", "source", "repoURL")
	if currentRevision == targetRevision && currentRepoURL == repoURL {
		return subroutineslib.OK(), nil
	}

	patchObj := &unstructured.Unstructured{}
	patchObj.SetGroupVersionKind(argocdApplicationGvk)
	patchObj.SetName(appName)
	patchObj.SetNamespace(appNamespace)
	if err := unstructured.SetNestedField(patchObj.Object, targetRevision, "spec", "source", "targetRevision"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(patchObj.Object, repoURL, "spec", "source", "repoURL"); err != nil {
		return subroutineslib.OK(), err
	}

	fieldManager := fmt.Sprintf("%s-%s", resourceFieldManager, inst.GetName())
	if err := r.client.Patch(ctx, patchObj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(fieldManager), ctrlruntimeclient.ForceOwnership); err != nil { //nolint:staticcheck // Apply via Patch is required for unstructured objects
		log.Error().Err(err).Msg("Failed to update ArgoCD Application")
		return subroutineslib.OK(), err
	}

	log.Info().
		Str("application", appName).
		Str("repoURL", repoURL).
		Str("targetRevision", targetRevision).
		Str("previousRevision", currentRevision).
		Msg("Updated ArgoCD Application")
	return subroutineslib.OK(), nil
}

func (r *ResourceSubroutine) resolveArgoCDSource(inst *unstructured.Unstructured) (repoURL, targetRevision, chartType string, err error) {
	getString := func(path ...string) string {
		val, _, _ := unstructured.NestedString(inst.Object, path...)
		return val
	}

	// Helm repository
	if helmRepo := getString("status", "resource", "access", "helmRepository"); helmRepo != "" {
		version := getString("status", "resource", "version")
		if version == "" {
			return "", "", "", fmt.Errorf("version not found for helm chart")
		}
		return helmRepo, version, "helm", nil
	}

	// Git repository
	if gitRepo := gitAccessURL(inst); gitRepo != "" {
		revision := firstNonEmpty(
			getString("status", "resource", "access", "ref"),
			getString("status", "component", "version"),
			getString("status", "resource", "version"),
			getString("status", "resource", "access", "commit"),
		)
		if revision == "" {
			return "", "", "", fmt.Errorf("no ref, version, or commit found for git chart")
		}
		return gitRepo, revision, "git", nil
	}

	// OCI image reference
	imageRef := getString("status", "resource", "access", "imageReference")
	if imageRef == "" {
		imageRef = getString("status", "resource", "imageReference")
	}
	if imageRef == "" {
		return "", "", "", fmt.Errorf("no helmRepository, repository, or imageReference found")
	}

	repoURL, err = ociref.ExtractRepoURL(imageRef)
	if err != nil {
		return "", "", "", err
	}

	version := getString("status", "resource", "version")
	if version == "" {
		return "", "", "", fmt.Errorf("version not found for OCI chart")
	}
	return repoURL, version, "oci", nil
}

// gitAccessURL returns the repository of a Git resource as the OCM controller
// reported it: the Git/v1 access type names it "repository", the GitHub access
// type an older component version still resolves with names it "repoUrl".
//
// TODO(ntnn): Drop this after a few releases. This is only kept so
// a newer pm-operator can still deploy an older release.
func gitAccessURL(inst *unstructured.Unstructured) string {
	for _, field := range []string{"repository", "repoUrl"} {
		if url, found, err := unstructured.NestedString(inst.Object, "status", "resource", "access", field); err == nil && found && url != "" {
			return url
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (r *ResourceSubroutine) updateArgoCDApplicationHelmValues(ctx context.Context, inst *unstructured.Unstructured, log *logger.Logger) (subroutineslib.Result, error) {
	appName, appNamespace := subroutines.ResourceTarget(inst)
	updatePath := parsePath(subroutines.ResourceMetadataValue(inst, "path"), "image.tag")
	pathStr := strings.Join(updatePath, ".")

	version, found, _ := unstructured.NestedString(inst.Object, "status", "resource", "version")
	if !found {
		return subroutineslib.OK(), fmt.Errorf("version not found")
	}

	existingApp := &unstructured.Unstructured{}
	existingApp.SetGroupVersionKind(argocdApplicationGvk)
	if err := r.client.Get(ctx, ctrlruntimeclient.ObjectKey{Name: appName, Namespace: appNamespace}, existingApp); err != nil {
		log.Info().Err(err).Str("application", appName).Msg("Application not found, waiting for creation")
		return subroutineslib.OK(), fmt.Errorf("application %s/%s not found", appNamespace, appName)
	}

	existingValues, _, _ := unstructured.NestedString(existingApp.Object, "spec", "source", "helm", "values")
	currentTag := getValueFromYAML(existingValues, updatePath)
	if currentTag == version {
		r.storeImageVersion(appNamespace, appName, pathStr, version)
		return subroutineslib.OK(), nil
	}

	updatedValues, err := subroutines.SetHelmValues(existingValues, []subroutines.ImageVersion{{Path: pathStr, Version: version}})
	if err != nil {
		return subroutineslib.OK(), err
	}

	patchObj := &unstructured.Unstructured{}
	patchObj.SetGroupVersionKind(argocdApplicationGvk)
	patchObj.SetName(appName)
	patchObj.SetNamespace(appNamespace)
	if err := unstructured.SetNestedField(patchObj.Object, updatedValues, "spec", "source", "helm", "values"); err != nil {
		return subroutineslib.OK(), err
	}

	fieldManager := fmt.Sprintf("%s-%s", resourceFieldManager, inst.GetName())
	if err := r.client.Patch(ctx, patchObj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(fieldManager), ctrlruntimeclient.ForceOwnership); err != nil { //nolint:staticcheck // Apply via Patch is required for unstructured objects
		return subroutineslib.OK(), err
	}

	log.Info().Str("application", appName).Str("path", pathStr).Str("version", version).Msg("Updated ArgoCD Application helm values")
	r.storeImageVersion(appNamespace, appName, pathStr, version)
	return subroutineslib.OK(), nil
}

func (r *ResourceSubroutine) storeImageVersion(namespace, name, path, version string) {
	if r.imageVersionStore != nil {
		r.imageVersionStore.Set(namespace, name, path, version)
	}
}

func parsePath(pathStr, defaultPath string) []string {
	if pathStr == "" {
		return strings.Split(defaultPath, ".")
	}
	return strings.Split(pathStr, ".")
}

func getValueFromYAML(yamlStr string, path []string) string {
	if yamlStr == "" {
		return ""
	}
	var m map[string]any
	if err := yaml.Unmarshal([]byte(yamlStr), &m); err != nil {
		return ""
	}
	val, _ := getNestedString(m, path...)
	return val
}

// getNestedString retrieves a nested string value from a map using a path
func getNestedString(m map[string]any, path ...string) (string, bool) {
	if len(path) == 0 {
		return "", false
	}
	current := m
	for _, key := range path[:len(path)-1] {
		val, ok := current[key]
		if !ok {
			return "", false
		}
		if valMap, ok := val.(map[string]any); ok {
			current = valMap
		} else {
			return "", false
		}
	}
	lastKey := path[len(path)-1]
	val, ok := current[lastKey]
	if !ok {
		return "", false
	}
	if strVal, ok := val.(string); ok {
		return strVal, true
	}
	return "", false
}

func (r *ResourceSubroutine) updateHelmRepository(ctx context.Context, inst *unstructured.Unstructured, log *logger.Logger) (subroutineslib.Result, error) {
	url, found, _ := unstructured.NestedString(inst.Object, "status", "resource", "access", "helmRepository")
	if !found || url == "" {
		return subroutineslib.StopWithRequeue(requeueShort, "helmRepository not available in Resource status"), nil
	}

	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(helmRepoGvk)
	obj.SetName(subroutines.TrimResourceSuffixes(inst.GetName()))
	ns := inst.GetNamespace()
	obj.SetNamespace(ns)
	_ = unstructured.SetNestedField(obj.Object, url, "spec", "url")
	_ = unstructured.SetNestedField(obj.Object, "generic", "spec", "provider")
	_ = unstructured.SetNestedField(obj.Object, "5m", "spec", "interval")

	if err := r.client.Patch(ctx, obj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(resourceFieldManager), ctrlruntimeclient.ForceOwnership); err != nil { //nolint:staticcheck // Apply via Patch is required for unstructured objects
		log.Error().Err(err).Msg("Failed to apply HelmRepository")
		return subroutineslib.OK(), err
	}
	return subroutineslib.OK(), nil
}

func (r *ResourceSubroutine) updateOciRepo(ctx context.Context, inst *unstructured.Unstructured, log *logger.Logger) (subroutineslib.Result, error) {
	version, found, err := unstructured.NestedString(inst.Object, "status", "resource", "version")
	if err != nil || !found || version == "" {
		log.Info().Err(err).Msg("Failed to get version from Resource status")
		if err == nil {
			err = fmt.Errorf("version not available in Resource status")
		}
		return subroutineslib.OK(), err
	}
	url, found, err := unstructured.NestedString(inst.Object, "status", "resource", "access", "imageReference")
	if err != nil || !found || url == "" {
		log.Info().Err(err).Msg("Failed to get imageReference from Resource status")
		if err == nil {
			err = fmt.Errorf("imageReference not available in Resource status")
		}
		return subroutineslib.OK(), err
	}

	// A plain-HTTP registry (a local test registry, an air-gapped mirror) is
	// recorded with http:// in the imageReference; Flux reaches it only with
	// spec.insecure, since spec.url is always oci://.
	insecure := strings.HasPrefix(url, "http://")
	url, err = ociref.NormalizeOCIURL(url, version)
	if err != nil {
		log.Error().Err(err).Str("url", url).Msg("Failed to parse Resource url")
		return subroutineslib.OK(), err
	}

	// One OCIRepository per chart version, never moved: a new chart reaches
	// Flux only when DeploymentSubroutine points the HelmRelease at it, in the
	// same apply as the values of its release.
	release, _ := subroutines.ResourceTarget(inst)
	name, err := subroutines.PinnedOCIRepositoryName(release, inst)
	if err != nil {
		return subroutineslib.OK(), err
	}
	log.Info().Str("ociRepository", name).Msg("Processing OCI Chart Resource")
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(ociRepoGvk)
	obj.SetName(name)
	obj.SetNamespace(inst.GetNamespace())
	obj.SetLabels(map[string]string{subroutines.ChartForLabel: release})

	// Set desired fields
	if err := unstructured.SetNestedField(obj.Object, version, "spec", "ref", "tag"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(obj.Object, url, "spec", "url"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(obj.Object, "generic", "spec", "provider"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(obj.Object, "1m0s", "spec", "interval"); err != nil {
		return subroutineslib.OK(), err
	}
	if insecure {
		if err := unstructured.SetNestedField(obj.Object, true, "spec", "insecure"); err != nil {
			return subroutineslib.OK(), err
		}
	}
	if err := unstructured.SetNestedMap(obj.Object, map[string]any{
		"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip",
		"operation": "copy",
	}, "spec", "layerSelector"); err != nil {
		return subroutineslib.OK(), err
	}

	// Apply using SSA (creates if not exists, updates if exists)
	if err := r.client.Patch(ctx, obj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(resourceFieldManager), ctrlruntimeclient.ForceOwnership); err != nil { //nolint:staticcheck // Apply via Patch is required for unstructured objects
		log.Error().Err(err).Msg("Failed to apply OCIRepository")
		return subroutineslib.OK(), err
	}
	return subroutineslib.OK(), nil
}

func (r *ResourceSubroutine) updateGitRepo(ctx context.Context, inst *unstructured.Unstructured, log *logger.Logger) (subroutineslib.Result, error) {
	commit, found, err := unstructured.NestedString(inst.Object, "status", "resource", "access", "commit")
	if err != nil || !found || commit == "" {
		log.Info().Err(err).Msg("Failed to get commit from Resource status")
		if err == nil {
			err = fmt.Errorf("commit not available in Resource status")
		}
		return subroutineslib.OK(), err
	}

	url := gitAccessURL(inst)
	if url == "" {
		log.Info().Msg("Failed to get the repository from the Resource status")
		return subroutineslib.OK(), errors.New("no repository available in Resource status")
	}

	// Update or create git repo
	log.Info().Msg("Processing Git Repository Resource")
	obj := &unstructured.Unstructured{}

	obj.SetGroupVersionKind(gitRepoGvk)
	obj.SetName(subroutines.TrimResourceSuffixes(inst.GetName()))
	ns := inst.GetNamespace()
	obj.SetNamespace(ns)

	// Set desired fields
	if err := unstructured.SetNestedField(obj.Object, commit, "spec", "ref", "commit"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(obj.Object, url, "spec", "url"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(obj.Object, "1m0s", "spec", "interval"); err != nil {
		return subroutineslib.OK(), err
	}
	if err := unstructured.SetNestedField(obj.Object, "5m", "spec", "timeout"); err != nil {
		return subroutineslib.OK(), err
	}

	// Apply using SSA (creates if not exists, updates if exists)
	if err := r.client.Patch(ctx, obj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(resourceFieldManager), ctrlruntimeclient.ForceOwnership); err != nil { //nolint:staticcheck // Apply via Patch is required for unstructured objects
		log.Error().Err(err).Msg("Failed to apply GitRepository")
		return subroutineslib.OK(), err
	}
	return subroutineslib.OK(), nil
}
