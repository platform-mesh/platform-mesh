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
	"maps"
	"slices"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/subroutines"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// DeploymentSubroutineFinalizer keeps the PlatformMesh until what the deployment applied is gone.
const DeploymentSubroutineFinalizer = "platform-mesh.core.platform-mesh.io/deployment-finalizer"

// operatorFieldManagerPrefix starts the server-side apply field manager of every
// subroutine: an object carrying one was applied by the operator.
const operatorFieldManagerPrefix = "platform-mesh-"

// authzWebhookManifests are the cert-manager manifests of the authorization webhook.
var authzWebhookManifests = []string{"selfsigned-issuer.yaml", "ca-cert.yaml", "ca-issuer.yaml", "webhook-cert.yaml"}

// teardownObject is an object of the deployment, found again by rendering the same
// templates Process applies.
type teardownObject struct {
	client ctrlruntimeclient.Client
	obj    *unstructured.Unstructured
	// stage names the template set the object was rendered from.
	stage string
	// derived marks an object that another object of the deployment names (the
	// Secret of a Certificate) instead of one that was rendered itself.
	derived bool
}

// Finalize removes what Process applied. It renders the same templates, so the
// profile and the PlatformMesh stay the single source of what exists, and deletes
// the result in reverse install order: services (dependents first), then the
// controllers, the OCM Resources and the Flux sources. A step is only started
// once the previous one is gone, so a controller never disappears before the
// objects it finalizes. Volumes are never deleted.
func (r *DeploymentSubroutine) Finalize(ctx context.Context, runtimeObj ctrlruntimeclient.Object) (subroutines.Result, error) {
	inst := runtimeObj.(*pmcorev1alpha1.PlatformMesh)

	templateVars, err := TemplateVars(ctx, inst, r.clientRuntime)
	if err != nil {
		return subroutines.OK(), err
	}

	rendered, services, err := r.desiredObjects(ctx, inst, templateVars)
	if err != nil {
		return subroutines.OK(), err
	}

	webhook, err := r.webhookObjects(ctx, inst)
	if err != nil {
		return subroutines.OK(), err
	}

	// Deleting a release makes controllers garbage-collect what they own, volumes
	// included. They hold user data, so let go of them first.
	if err := r.retainVolumes(ctx, rendered); err != nil {
		return subroutines.OK(), err
	}

	for _, group := range teardownGroups(rendered, services, webhook) {
		steps, err := r.crdProvidersLast(ctx, group)
		if err != nil {
			return subroutines.OK(), err
		}
		for _, step := range steps {
			pending, err := removeObjects(ctx, step)
			if err != nil {
				return subroutines.OK(), err
			}
			if pending {
				return subroutines.StopWithRequeue(DefaultRequeueInterval, "Waiting for the deployed resources to be deleted"), nil
			}
		}
	}
	logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName()).Info().Msg("Deployed resources deleted")
	return subroutines.OK(), nil
}

// desiredObjects renders what Process applies, from the same profile, PlatformMesh and
// templates, and returns it without touching the cluster. Objects are paired with the
// client Process applies them with. It also returns the services of the profile.
func (r *DeploymentSubroutine) desiredObjects(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, templateVars apiextensionsv1.JSON) ([]teardownObject, map[string]any, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())
	var objs []teardownObject
	collect := func(stage string, client func(*unstructured.Unstructured) ctrlruntimeclient.Client) func(string, *unstructured.Unstructured) error {
		return func(_ string, obj *unstructured.Unstructured) error {
			objs = append(objs, teardownObject{client: client(obj), obj: obj, stage: stage})
			return nil
		}
	}
	infra := func(*unstructured.Unstructured) ctrlruntimeclient.Client { return r.clientInfra }
	runtime := func(*unstructured.Unstructured) ctrlruntimeclient.Client { return r.clientRuntime }
	routed := func(obj *unstructured.Unstructured) ctrlruntimeclient.Client {
		if obj.GetAPIVersion() == "delivery.ocm.software/v1alpha1" && obj.GetKind() == "Resource" {
			return r.clientRuntime
		}
		return r.clientInfra
	}
	skipFile := func(vars map[string]any) func(string) bool {
		tech, _ := vars["deploymentTechnology"].(string)
		return deploymentTechFileFilter(strings.ToLower(tech), log)
	}

	infraVars, err := r.templateVarsFromProfileInfra(ctx, inst, templateVars, r.cfgOperator)
	if err != nil {
		return nil, nil, err
	}
	runtimeVars, err := r.buildRuntimeTemplateVars(ctx, inst, templateVars)
	if err != nil {
		return nil, nil, err
	}
	componentVars, _, err := r.buildComponentsTemplateVars(ctx, inst, templateVars)
	if err != nil {
		return nil, nil, err
	}
	for _, stage := range []struct {
		name, dir string
		vars      map[string]any
		skip      func(string) bool
		client    func(*unstructured.Unstructured) ctrlruntimeclient.Client
	}{
		{"infra", "infra/infra", infraVars, skipFile(infraVars), infra},
		{"runtime", "infra/runtime", runtimeVars, nil, routed},
		{"components-runtime", "components/runtime", componentVars, nil, runtime},
		{"components-infra", "components/infra", componentVars, skipFile(componentVars), infra},
	} {
		if err := r.walkTemplates(stage.dir, stage.vars, stage.skip, log, collect(stage.name, stage.client)); err != nil {
			return nil, nil, err
		}
	}
	values, _ := componentVars["values"].(map[string]any)
	services, _ := values["services"].(map[string]any)
	return objs, services, nil
}

// crdProvidersLast splits a group into two steps: the releases that ship CRDs go
// once the others are gone. Resources of one release can carry finalizers that
// only a controller of another release in the group runs (a ClusterAccess of the
// marketplace, finalized by the gateway). Helm marks the CRDs of a release with its name.
func (r *DeploymentSubroutine) crdProvidersLast(ctx context.Context, group []teardownObject) ([][]teardownObject, error) {
	crds := &unstructured.UnstructuredList{}
	crds.SetAPIVersion("apiextensions.k8s.io/v1")
	crds.SetKind("CustomResourceDefinitionList")
	if err := r.clientRuntime.List(ctx, crds); err != nil {
		return nil, err
	}
	shipped := map[string]bool{}
	for _, crd := range crds.Items {
		annotations := crd.GetAnnotations()
		if name := annotations["meta.helm.sh/release-name"]; name != "" {
			shipped[annotations["meta.helm.sh/release-namespace"]+"/"+name] = true
		}
	}
	var consumers, providers []teardownObject
	for _, o := range group {
		if shipped[helmReleaseOf(o.obj)] {
			providers = append(providers, o)
		} else {
			consumers = append(consumers, o)
		}
	}
	return [][]teardownObject{consumers, providers}, nil
}

// helmReleaseOf returns "<namespace>/<name>" of the Helm release a HelmRelease installs.
func helmReleaseOf(obj *unstructured.Unstructured) string {
	if obj.GetKind() != "HelmRelease" {
		return ""
	}
	name, _, _ := unstructured.NestedString(obj.Object, "spec", "releaseName")
	if name == "" {
		name = obj.GetName()
	}
	namespace, _, _ := unstructured.NestedString(obj.Object, "spec", "storageNamespace")
	if namespace == "" {
		namespace, _, _ = unstructured.NestedString(obj.Object, "spec", "targetNamespace")
	}
	if namespace == "" {
		namespace = obj.GetNamespace()
	}
	return namespace + "/" + name
}

// teardownGroups orders the objects of the deployment for deletion.
func teardownGroups(rendered []teardownObject, services map[string]any, webhook []teardownObject) [][]teardownObject {
	byWave := map[int][]teardownObject{}
	var controllers, resources []teardownObject
	for _, o := range rendered {
		switch {
		case o.obj.GetKind() == "Resource" && o.obj.GetAPIVersion() == "delivery.ocm.software/v1alpha1":
			resources = append(resources, o)
		case o.stage == "components-infra":
			rank := teardownRank(o.obj, rendered, services)
			byWave[rank] = append(byWave[rank], o)
		default:
			controllers = append(controllers, o)
		}
	}
	waves := slices.Sorted(maps.Keys(byWave))
	slices.Reverse(waves)

	groups := make([][]teardownObject, 0, len(waves)+4)
	for _, wave := range waves {
		groups = append(groups, byWave[wave])
	}
	groups = append(groups, controllers, resources, sourcesOf(rendered), webhook)
	return groups
}

// teardownRank orders the services: the higher the rank, the earlier it goes. Flux
// installs a release after the ones it dependsOn, so the rank of a release is the
// length of its longest chain of dependencies: it is removed before every release
// it depends on. ArgoCD installs by sync wave, lowest first, and removes the highest first.
func teardownRank(obj *unstructured.Unstructured, rendered []teardownObject, services map[string]any) int {
	if obj.GetKind() == "Application" {
		return syncWaveOf(services, obj.GetName())
	}
	dependsOn := map[string][]string{}
	for _, o := range rendered {
		deps, _, _ := unstructured.NestedSlice(o.obj.Object, "spec", "dependsOn")
		for _, dep := range deps {
			if m, ok := dep.(map[string]any); ok {
				if name, _ := m["name"].(string); name != "" {
					dependsOn[o.obj.GetName()] = append(dependsOn[o.obj.GetName()], name)
				}
			}
		}
	}
	var depth func(name string, path map[string]bool) int
	depth = func(name string, path map[string]bool) int {
		if path[name] {
			return 0
		}
		path[name] = true
		defer delete(path, name)
		longest := 0
		for _, dep := range dependsOn[name] {
			longest = max(longest, 1+depth(dep, path))
		}
		return longest
	}
	return depth(obj.GetName(), map[string]bool{})
}

// syncWaveOf returns the ArgoCD sync wave of a service.
func syncWaveOf(services map[string]any, name string) int {
	config, _ := services[name].(map[string]any)
	switch wave := config["syncWave"].(type) {
	case int:
		return wave
	case int64:
		return int(wave)
	case float64:
		return int(wave)
	}
	return 0
}

// sourcesOf returns the Flux sources the rendered releases install their chart from.
func sourcesOf(rendered []teardownObject) []teardownObject {
	var sources []teardownObject
	for _, o := range rendered {
		if o.obj.GetKind() != "HelmRelease" {
			continue
		}
		ref, found, _ := unstructured.NestedMap(o.obj.Object, "spec", "chartRef")
		if !found {
			ref, found, _ = unstructured.NestedMap(o.obj.Object, "spec", "chart", "spec", "sourceRef")
		}
		kind, _ := ref["kind"].(string)
		name, _ := ref["name"].(string)
		if !found || kind == "" || name == "" {
			continue
		}
		namespace, _ := ref["namespace"].(string)
		if namespace == "" {
			namespace = o.obj.GetNamespace()
		}
		source := &unstructured.Unstructured{}
		source.SetAPIVersion("source.toolkit.fluxcd.io/v1")
		source.SetKind(kind)
		source.SetName(name)
		source.SetNamespace(namespace)
		sources = append(sources, teardownObject{client: o.client, obj: source})
	}
	return sources
}

// webhookObjects returns what manageAuthorizationWebhookSecrets applies: the
// cert-manager manifests, the Secrets their Certificates issue and the kcp webhook Secret.
func (r *DeploymentSubroutine) webhookObjects(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh) ([]teardownObject, error) {
	log := logger.LoadLoggerFromContext(ctx)
	secret := func(name, namespace string) teardownObject {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion("v1")
		obj.SetKind("Secret")
		obj.SetName(name)
		obj.SetNamespace(namespace)
		return teardownObject{client: r.clientRuntime, obj: obj, derived: true}
	}

	var objs []teardownObject
	for _, file := range authzWebhookManifests {
		obj, err := unstructuredFromFS(r.k8sManifests, "pm-openfga-authz-webhook/"+file, map[string]any{}, log)
		if err != nil {
			return nil, err
		}
		objs = append(objs, teardownObject{client: r.clientRuntime, obj: &obj})
		if name, _, _ := unstructured.NestedString(obj.Object, "spec", "secretName"); name != "" {
			objs = append(objs, secret(name, obj.GetNamespace()))
		}
	}
	return append(objs, secret(r.cfgOperator.Subroutines.Deployment.AuthorizationWebhookSecretName, inst.Namespace)), nil
}

// retainVolumes detaches the PersistentVolumeClaims of the namespaces the releases
// deploy into from their owners. The claims and volumes themselves stay untouched.
func (r *DeploymentSubroutine) retainVolumes(ctx context.Context, rendered []teardownObject) error {
	namespaces := map[string]bool{}
	for _, o := range rendered {
		if o.obj.GetKind() != "HelmRelease" && o.obj.GetKind() != "Application" {
			continue
		}
		if namespace := o.obj.GetNamespace(); namespace != "" {
			namespaces[namespace] = true
		}
		for _, path := range [][]string{{"spec", "targetNamespace"}, {"spec", "destination", "namespace"}} {
			if namespace, _, _ := unstructured.NestedString(o.obj.Object, path...); namespace != "" {
				namespaces[namespace] = true
			}
		}
	}
	for namespace := range namespaces {
		claims := &corev1.PersistentVolumeClaimList{}
		if err := r.clientRuntime.List(ctx, claims, ctrlruntimeclient.InNamespace(namespace)); err != nil {
			return err
		}
		for i := range claims.Items {
			claim := &claims.Items[i]
			if len(claim.OwnerReferences) == 0 {
				continue
			}
			patch := ctrlruntimeclient.MergeFrom(claim.DeepCopy())
			claim.OwnerReferences = nil
			if err := r.clientRuntime.Patch(ctx, claim, patch); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeObjects deletes the objects of a group and reports whether any is still there.
// An object the operator did not apply is left alone, whatever its name.
func removeObjects(ctx context.Context, objs []teardownObject) (bool, error) {
	pending := false
	for _, o := range objs {
		live := o.obj.DeepCopy()
		err := o.client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(live), live)
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !o.derived && !appliedByOperator(live) {
			continue
		}
		pending = true
		if !live.GetDeletionTimestamp().IsZero() {
			continue
		}
		if err := o.client.Delete(ctx, live, ctrlruntimeclient.Preconditions{UID: ptr.To(live.GetUID())}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return false, err
		}
	}
	return pending, nil
}

func appliedByOperator(obj *unstructured.Unstructured) bool {
	return slices.ContainsFunc(obj.GetManagedFields(), func(f metav1.ManagedFieldsEntry) bool {
		return strings.HasPrefix(f.Manager, operatorFieldManagerPrefix)
	})
}
