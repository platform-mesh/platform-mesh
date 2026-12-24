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

package migrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	"go.platform-mesh.io/apis/authorization/migration"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

var writerReleases = []string{"account-operator", "iam-service", "pm-openfga-operator"}

func (e *Env) writerPause(ctx context.Context, instance *unstructured.Unstructured) (map[string]any, error) {
	hpas, err := e.kube.AutoscalingV2().HorizontalPodAutoscalers(e.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	for _, h := range hpas.Items {
		if h.Spec.ScaleTargetRef.Kind == "Deployment" && slices.Contains(authorizationWriters, h.Spec.ScaleTargetRef.Name) {
			return nil, fmt.Errorf("disable writer autoscaler %s before migration", h.Name)
		}
	}
	cm, err := e.kube.CoreV1().ConfigMaps(e.Namespace).Get(ctx, profileConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	var profile map[string]any
	if err := yaml.Unmarshal([]byte(cm.Data[profileKey]), &profile); err != nil {
		return nil, err
	}
	overrides, _, err := unstructured.NestedMap(instance.Object, "spec", "values")
	if err != nil {
		return nil, err
	}
	if services, ok := overrides["services"].(map[string]any); ok {
		overrides = services
	}
	changes := map[string]any{}
	for _, name := range writerReleases {
		_, err := e.dynamic.Resource(helmReleaseGVR).Namespace(e.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			for _, writer := range authorizationWriters {
				if writer == name || strings.HasPrefix(writer, name+"-") {
					if _, getErr := e.kube.AppsV1().Deployments(e.Namespace).Get(ctx, writer, metav1.GetOptions{}); !apierrors.IsNotFound(getErr) {
						return nil, fmt.Errorf("cannot pause %s without its HelmRelease", writer)
					}
				}
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		changesForRelease, err := pauseValues(profile, overrides, name)
		if err != nil {
			return nil, err
		}
		for k, v := range changesForRelease {
			changes[k] = v
		}
	}
	return changes, nil
}

func pauseValues(profile, overrides map[string]any, name string) (map[string]any, error) {
	service, found, err := unstructured.NestedMap(profile, "components", "services", name)
	if err != nil || !found {
		return nil, fmt.Errorf("missing or invalid profile for %s", name)
	}
	prefix := "components.services." + name
	if _, found, err := unstructured.NestedFieldNoCopy(overrides, name, "postRenderers"); found || err != nil {
		return nil, fmt.Errorf("remove %s postRenderer override before migration", name)
	}
	renderers, _, err := unstructured.NestedSlice(service, "postRenderers")
	if err != nil {
		return nil, err
	}
	if name == "account-operator" {
		if _, found, err := unstructured.NestedFieldNoCopy(overrides, name, "values", "deployment", "replicas"); found || err != nil || strings.Contains(fmt.Sprint(renderers), "replicas") {
			return nil, fmt.Errorf("conflicting %s replica override", name)
		}
		return map[string]any{prefix + ".values.deployment.replicas": 0}, nil
	}
	return map[string]any{prefix + ".postRenderers": migration.Pause(renderers)}, nil
}

func releaseReady(hr *unstructured.Unstructured) bool {
	conditions, _, _ := unstructured.NestedSlice(hr.Object, "status", "conditions")
	for _, raw := range conditions {
		c, _ := raw.(map[string]any)
		if c["type"] == "Ready" && c["status"] == "True" && c["observedGeneration"] == hr.GetGeneration() {
			return true
		}
	}
	return false
}

func (e *Env) writersReconciled(ctx context.Context, paused bool) (bool, string, error) {
	instance, err := e.dynamic.Resource(platformMeshGVR).Namespace(e.Namespace).Get(ctx, platformMesh, metav1.GetOptions{})
	if err != nil {
		return false, "", err
	}
	for _, name := range writerReleases {
		enabled, _, _ := unstructured.NestedBool(instance.Object, "spec", "services", name, "enabled")
		if name == "pm-openfga-operator" {
			backend, _, _ := unstructured.NestedString(instance.Object, "status", "authorization", "backend")
			if backend == "kube" {
				enabled = false
			}
		}
		hr, err := e.dynamic.Resource(helmReleaseGVR).Namespace(e.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if enabled {
				return false, "waiting for HelmRelease " + name, nil
			}
			continue
		}
		if err != nil {
			return false, "", err
		}
		renderers, _, err := unstructured.NestedSlice(hr.Object, "spec", "postRenderers")
		if err != nil {
			return false, "", err
		}
		held := migration.Paused(renderers)
		if paused && name == "account-operator" {
			n, _, _ := unstructured.NestedFieldNoCopy(hr.Object, "spec", "values", "deployment", "replicas")
			held = held || fmt.Sprint(n) == "0"
		}
		if held != paused || !releaseReady(hr) {
			return false, "waiting for HelmRelease " + name, nil
		}
		if paused {
			continue
		}
		deployments, err := e.kube.AppsV1().Deployments(e.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, "", err
		}
		found := false
		for _, d := range deployments.Items {
			if d.Annotations["meta.helm.sh/release-name"] != name {
				continue
			}
			found = true
			if d.Status.ObservedGeneration < d.Generation || d.Spec.Replicas == nil || *d.Spec.Replicas == 0 || d.Status.UpdatedReplicas != *d.Spec.Replicas || d.Status.AvailableReplicas < *d.Spec.Replicas || d.Status.Replicas != *d.Spec.Replicas {
				return false, "waiting for deployment " + d.Name, nil
			}
		}
		if !found {
			return false, "waiting for deployments of " + name, nil
		}
	}
	if paused {
		return e.checkAuthorizationWriters(ctx)
	}
	return true, "", nil
}

func (e *Env) waitWriters(ctx context.Context, paused bool) error {
	return e.poll(ctx, func(ctx context.Context) (bool, string, error) { return e.writersReconciled(ctx, paused) })
}

func (e *Env) releaseWriters(ctx context.Context, instance *unstructured.Unstructured) error {
	patch := fmt.Appendf(nil, `{"metadata":{"resourceVersion":%q,"annotations":{%q:null,"reconcile.fluxcd.io/requestedAt":%q}}}`, instance.GetResourceVersion(), pmauthorization.MigratedBackendAnnotation, time.Now().UTC().Format(time.RFC3339Nano))
	_, err := e.dynamic.Resource(platformMeshGVR).Namespace(e.Namespace).Patch(ctx, platformMesh, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return err
	}
	return e.waitWriters(ctx, false)
}
