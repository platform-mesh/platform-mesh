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
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/rs/zerolog/log"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	k8smanifests "go.platform-mesh.io/apis/static-assets/k8s"
	pmconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh-operator/gotemplates"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"
	"go.platform-mesh.io/platform-mesh-operator/internal/metrics"
	"go.platform-mesh.io/platform-mesh-operator/pkg/merge"
	"go.platform-mesh.io/subroutines"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const DeploymentSubroutineName = "DeploymentSubroutine"

const (
	deploymentTechFluxCD = "fluxcd"
	deploymentTechArgoCD = "argocd"
)

type DeploymentSubroutine struct {
	clientInfra   ctrlruntimeclient.Client
	clientRuntime ctrlruntimeclient.Client
	cfg           *pmconfig.CommonServiceConfig
	// k8sManifests is the manifest tree applied to the runtime cluster,
	// usually the embedded manifests/k8s.
	k8sManifests fs.FS
	// gotemplates is the template tree rendered by this subroutine, usually
	// the embedded gotemplates/ directory.
	gotemplates       fs.FS
	cfgOperator       *config.OperatorConfig
	imageVersionStore *ImageVersionStore
}

const (
	// argoPlaceholderRepoURL is set by templates and replaced by ResourceSubroutine with actual OCM values
	argoPlaceholderRepoURL = "PLACEHOLDER_TO_BE_SET_BY_RESOURCE_SUBROUTINE"
	// kcpWebhookSecretManifest is the kcp webhook secret in k8sManifests.
	kcpWebhookSecretManifest = "pm-openfga-authz-webhook/kcp-webhook-secret.yaml"
)

func NewDeploymentSubroutine(clientRuntime ctrlruntimeclient.Client, clientInfra ctrlruntimeclient.Client, cfg *pmconfig.CommonServiceConfig, operatorCfg *config.OperatorConfig) *DeploymentSubroutine {
	sub := &DeploymentSubroutine{
		cfg:           cfg,
		clientInfra:   clientInfra,
		clientRuntime: clientRuntime,
		k8sManifests:  k8smanifests.Resources,
		gotemplates:   gotemplates.Resources,
		cfgOperator:   operatorCfg,
	}

	return sub
}

// SetImageVersionStore sets the shared ImageVersionStore used to merge
// Resource-managed image versions into ArgoCD Application helm values.
func (r *DeploymentSubroutine) SetImageVersionStore(store *ImageVersionStore) {
	r.imageVersionStore = store
}

func (r *DeploymentSubroutine) GetName() string {
	return DeploymentSubroutineName
}

const accountFenceFinalizer = "authorization.platform-mesh.io/account-migration"

func (r *DeploymentSubroutine) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	instance := obj.(*pmcorev1alpha1.PlatformMesh)
	status := instance.Status.Authorization
	if status != nil && status.Existing && status.Phase != pmcorev1alpha1.AuthorizationActive {
		if err := r.removeAccountFence(ctx, instance); err != nil {
			return subroutines.OK(), err
		}
	}
	return subroutines.OK(), nil
}

func (r *DeploymentSubroutine) Finalizers(obj ctrlruntimeclient.Object) []string {
	instance := obj.(*pmcorev1alpha1.PlatformMesh)
	status := instance.Status.Authorization
	if slices.Contains(instance.Finalizers, accountFenceFinalizer) ||
		(status != nil && status.Existing && status.Phase != pmcorev1alpha1.AuthorizationActive) {
		return []string{accountFenceFinalizer}
	}
	return nil
}

func (r *DeploymentSubroutine) Process(ctx context.Context, runtimeObj ctrlruntimeclient.Object) (res subroutines.Result, err error) {
	start := time.Now()
	defer func() {
		labelResult := "success"
		if err != nil {
			labelResult = "error"
		}
		metrics.SubroutineTotal.WithLabelValues(r.GetName(), labelResult).Inc()
		metrics.SubroutineDuration.WithLabelValues(r.GetName()).Observe(time.Since(start).Seconds())
	}()
	inst := runtimeObj.(*pmcorev1alpha1.PlatformMesh)
	if err = validateAuthorizationBackend(inst); err != nil {
		return subroutines.OK(), err
	}
	if authorizationRolloutRequested(inst) && inst.Status.Authorization == nil {
		if err = r.recordAuthorizationBackend(ctx, inst); err != nil {
			return subroutines.OK(), err
		}
		return subroutines.StopWithRequeue(DefaultRequeueInterval, "persisting installation authorization backend"), nil
	}
	// Leave the installed releases in place while kcp setup and scoped
	// credentials finish. Legacy account initializers can finish pending
	// work before their replacement charts scale to zero.
	if status := inst.Status.Authorization; status != nil && status.Existing && status.Phase == pmcorev1alpha1.AuthorizationPreparing {
		return r.advanceAuthorizationRollout(ctx, inst)
	}
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())
	operatorCfg := pmconfig.LoadConfigFromContext(ctx).(config.OperatorConfig)

	// Create DeploymentComponents Version
	templateVars, err := TemplateVars(ctx, inst, r.clientRuntime)
	if err != nil {
		return subroutines.OK(), err
	}

	deploymentTech := r.cfgOperator.Infra.GetDeploymentTechnology()

	// The release whose inputs the HelmReleases are written with (see rollout.go).
	release, gated, oErr := targetRelease(ctx, r.clientRuntime, inst)
	if oErr != nil {
		return subroutines.OK(), oErr
	}
	gated = gated && deploymentTech == deploymentTechFluxCD
	// While the Component has not resolved its version, the OCM Resources are
	// rendered, to know which exist, but not applied: re-applying them would
	// change their release fence. The gate then holds back every HelmRelease
	// they feed; everything else is still applied.
	applyResources := !gated || release != ""
	if !applyResources {
		log.Info().Msg("OCM Component has not resolved its version, holding back the HelmReleases it feeds")
	}

	// OCM Resources first: the HelmReleases below are written from their status.
	renderedResources, oErr := r.renderAndApplyRuntimeTemplates(ctx, inst, templateVars, release, applyResources)
	if oErr != nil {
		log.Error().Err(oErr).Msg("Failed to render and apply runtime templates")
		return subroutines.OK(), oErr
	}
	log.Debug().Msg("Successfully rendered and applied runtime templates")

	componentsResources, oErr := r.renderAndApplyComponentsRuntimeTemplates(ctx, inst, release, applyResources)
	if oErr != nil {
		log.Error().Err(oErr).Msg("Failed to render and apply components runtime templates")
		return subroutines.OK(), oErr
	}
	maps.Copy(renderedResources, componentsResources)
	log.Debug().Msg("Successfully rendered and applied components runtime templates")

	var gate *rolloutGate
	if gated {
		gate, oErr = newRolloutGate(ctx, r.clientRuntime, inst.Namespace, release, renderedResources)
		if oErr != nil {
			return subroutines.OK(), oErr
		}
	}

	// Render and apply infra templates directly from gotemplates/infra/infra using configuration
	infraReleases, oErr := r.renderAndApplyInfraTemplates(ctx, inst, templateVars, gate)
	if oErr != nil {
		log.Error().Err(oErr).Msg("Failed to render and apply infra templates")
		return subroutines.OK(), oErr
	}
	log.Debug().Msg("Successfully rendered and applied infra templates")

	// Render and apply components infra templates (HelmReleases for services)
	componentsReleases, oErr := r.renderAndApplyComponentsInfraTemplates(ctx, inst, gate)
	if oErr != nil {
		log.Error().Err(oErr).Msg("Failed to render and apply components infra templates")
		return subroutines.OK(), oErr
	}
	log.Debug().Msg("Successfully rendered and applied components infra templates")

	if gate != nil {
		for key, repo := range gate.pinned {
			namespace, name, _ := strings.Cut(key, "/")
			if oErr := pruneChartRepositories(ctx, r.clientInfra, namespace, name, repo, log); oErr != nil {
				return subroutines.OK(), oErr
			}
		}
		for _, warning := range gate.warnings {
			log.Warn().Msg(warning)
		}
		if len(gate.pending) > 0 {
			// Not an error, and not a reason to stop the chain: the held-back
			// releases keep their deployed set until the inputs of the target
			// release are resolved, while the later subroutines carry on.
			log.Info().Str("release", release).Msg(gate.pendingMessage())
			defer func() {
				if err == nil && res.IsContinue() {
					res = subroutines.Pending(DefaultRequeueInterval, gate.pendingMessage())
				}
			}()
		}
	}

	oErr = pruneHelmReleases(ctx, r.clientInfra, infraReleases, componentsReleases, log)
	if oErr != nil {
		log.Error().Err(oErr).Msg("Failed to prune HelmReleases")
		return subroutines.OK(), oErr
	}

	for _, crd := range []string{"issuers.cert-manager.io", "certificates.cert-manager.io"} {
		established, err := isCRDEstablished(ctx, r.clientRuntime, crd)
		if err != nil {
			log.Error().Err(err).Str("crd", crd).Msg("Failed to check cert-manager CRD")
			return subroutines.OK(), err
		}
		if !established {
			return subroutines.StopWithRequeue(DefaultRequeueInterval, fmt.Sprintf("cert-manager CRD %s is not established", crd)), nil
		}
	}

	// Kept without OpenFGA as well: the portal mounts the webhook CA.
	webhookResult, oErr := r.manageAuthorizationWebhookSecrets(ctx, inst)
	if oErr != nil {
		log.Info().Msg("Failed to manage authorization webhook secrets")
		return subroutines.OK(), oErr
	}

	// Check if istio-proxy is injected
	if r.cfgOperator.Subroutines.Deployment.EnableIstio {
		// Wait for istiod release to be ready before continuing
		rel, err := getDeploymentResource(ctx, r.clientInfra, "istio-istiod", inst.Namespace, deploymentTech)
		if err != nil {
			log.Error().Err(err).Msg("Failed to get istio-istiod resource")
			return subroutines.OK(), err
		}
		if deploymentTech == deploymentTechArgoCD {
			// For ArgoCD Applications, check status.sync.status and status.health.status directly
			syncStatus, found, _ := unstructured.NestedString(rel.Object, "status", "sync", "status")
			healthStatus, healthFound, _ := unstructured.NestedString(rel.Object, "status", "health", "status")

			if !found || syncStatus != "Synced" {
				return subroutines.StopWithRequeue(DefaultRequeueInterval, "istio-istiod Application is not synced"), nil
			}
			if !healthFound || healthStatus != "Healthy" {
				return subroutines.StopWithRequeue(DefaultRequeueInterval, "istio-istiod Application is not healthy"), nil
			}
		}

		if deploymentTech == deploymentTechFluxCD {
			// For FluxCD HelmReleases, check Ready condition
			if !matchesConditionWithStatus(rel, "Ready", "True") {
				return subroutines.StopWithRequeue(DefaultRequeueInterval, "istio-istiod Release is not ready"), nil
			}
		}

		hasProxy, pod, err := r.hasIstioProxyInjected(ctx, "platform-mesh-operator", "platform-mesh-system")
		if err != nil {
			log.Error().Err(err).Msg("Failed to check if istio-proxy is injected")
			return subroutines.OK(), err
		}
		// When running the operator locally there will never be a proxy
		if !r.cfg.IsLocal && !hasProxy {
			log.Info().Msg("Restarting operator to ensure istio-proxy is injected")
			err := r.clientInfra.Delete(ctx, pod)
			if err != nil {
				log.Error().Err(err).Msg("Failed to delete istio-proxy pod")
				return subroutines.OK(), err
			}
			// Forcing a pod restart
			os.Exit(0)
		}
	}

	// Wait for kcp release to be ready before continuing
	rootShard := &unstructured.Unstructured{}
	rootShard.SetGroupVersionKind(schema.GroupVersionKind{Group: "operator.kcp.io", Version: "v1alpha1", Kind: "RootShard"})
	// Wait for root shard to be ready
	err = r.clientRuntime.Get(ctx, types.NamespacedName{Name: operatorCfg.KCP.RootShardName, Namespace: operatorCfg.KCP.Namespace}, rootShard)
	if err != nil || !matchesConditionWithStatus(rootShard, "Available", "True") {
		return subroutines.StopWithRequeue(DefaultRequeueInterval, "RootShard is not ready"), nil
	}

	frontProxy := &unstructured.Unstructured{}
	frontProxy.SetGroupVersionKind(schema.GroupVersionKind{Group: "operator.kcp.io", Version: "v1alpha1", Kind: "FrontProxy"})
	// Wait for root shard to be ready
	err = r.clientRuntime.Get(ctx, types.NamespacedName{Name: operatorCfg.KCP.FrontProxyName, Namespace: operatorCfg.KCP.Namespace}, frontProxy)
	if err != nil || !matchesConditionWithStatus(frontProxy, "Available", "True") {
		return subroutines.StopWithRequeue(DefaultRequeueInterval, "FrontProxy is not ready"), nil
	}
	if result, err := r.advanceAuthorizationRollout(ctx, inst); err != nil || result.Requeue() > 0 {
		return result, err
	}
	return webhookResult, nil
}

// buildInfraTemplateVars builds infrastructure inputs from template variables and operator configuration.
func (r *DeploymentSubroutine) buildInfraTemplateVars(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, templateVars apiextensionsv1.JSON, config *config.OperatorConfig) (map[string]any, error) {
	tmplVars := make(map[string]any)
	if len(templateVars.Raw) > 0 {
		if err := json.Unmarshal(templateVars.Raw, &tmplVars); err != nil {
			return nil, errors.Wrap(err, "Failed to parse templateVars")
		}
	}
	if tmplVars == nil {
		tmplVars = make(map[string]any)
	}
	tmplVars["releaseNamespace"] = inst.Namespace
	tmplVars["helmReleaseNamespace"] = inst.Namespace
	tmplVars["kubeConfigEnabled"] = config.RemoteRuntime.IsEnabled()
	if config.RemoteRuntime.IsEnabled() {
		tmplVars["kubeConfigSecretName"] = config.RemoteRuntime.InfraSecretName
		tmplVars["kubeConfigSecretKey"] = config.RemoteRuntime.InfraSecretKey
	}
	tmplVars["deploymentTechnology"] = config.Infra.GetDeploymentTechnology()
	ocmVars, err := ocmTemplateVars(inst.Spec.OCM)
	if err != nil {
		return nil, err
	}
	tmplVars["ocm"] = ocmVars
	for k, v := range getExposureParams(inst, r.cfgOperator.Exposure).templateVars(r.cfgOperator.KCP) {
		tmplVars[k] = v
	}
	rendered, err := renderTemplatesInValue(tmplVars, tmplVars)
	if err != nil {
		return nil, errors.Wrap(err, "Failed to render infrastructure template vars")
	}
	if renderedMap, ok := rendered.(map[string]any); ok {
		tmplVars = renderedMap
	}
	return tmplVars, nil
}

// buildRuntimeTemplateVars merges templateVars and PlatformMesh.spec for runtime templates.
func (r *DeploymentSubroutine) buildRuntimeTemplateVars(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, templateVars apiextensionsv1.JSON) (map[string]any, error) {
	log := logger.LoadLoggerFromContext(ctx)

	baseVars := make(map[string]any)
	if len(templateVars.Raw) > 0 {
		if err := json.Unmarshal(templateVars.Raw, &baseVars); err != nil {
			return nil, errors.Wrap(err, "Failed to parse templateVars")
		}
	}

	if baseVars == nil {
		baseVars = make(map[string]any)
	}

	// Merge PlatformMesh.spec.Values
	var specValues map[string]any
	if len(inst.Spec.Values.Raw) > 0 {
		if err := json.Unmarshal(inst.Spec.Values.Raw, &specValues); err != nil {
			return nil, errors.Wrap(err, "Failed to parse PlatformMesh.spec.Values")
		}
		var err error
		baseVars, err = merge.MergeMaps(baseVars, specValues, log)
		if err != nil {
			return nil, errors.Wrap(err, "Failed to merge PlatformMesh.spec.Values")
		}
	}

	baseVars["deploymentTechnology"] = r.cfgOperator.Infra.GetDeploymentTechnology()
	ocmVars, err := ocmTemplateVars(inst.Spec.OCM)
	if err != nil {
		return nil, err
	}
	baseVars["ocm"] = ocmVars

	baseVars["releaseNamespace"] = inst.Namespace
	baseVars["helmReleaseNamespace"] = inst.Namespace
	baseVars["kubeConfigEnabled"] = r.cfgOperator.RemoteRuntime.IsEnabled()
	if r.cfgOperator.RemoteRuntime.IsEnabled() {
		baseVars["kubeConfigSecretName"] = r.cfgOperator.RemoteRuntime.InfraSecretName
		baseVars["kubeConfigSecretKey"] = r.cfgOperator.RemoteRuntime.InfraSecretKey
	}

	return baseVars, nil
}

// ocmTemplateVars exposes PlatformMesh.spec.ocm to the deployment templates.
func ocmTemplateVars(spec *pmcorev1alpha1.OCMConfig) (map[string]any, error) {
	if spec == nil {
		return nil, nil
	}
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(spec)
	if err != nil {
		return nil, errors.Wrap(err, "Failed to serialize PlatformMesh.spec.ocm")
	}
	return data, nil
}

// buildComponentsTemplateVars combines service defaults, values Secrets and CR overrides into the data
// structure expected by gotemplates/components (root keys: values, releaseNamespace).
// The second return value is the set of HelmRelease keys ("namespace/name") that are disabled and meant to be removed.
func (r *DeploymentSubroutine) buildComponentsTemplateVars(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh) (map[string]any, map[string]struct{}, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	exposure := getExposureParams(inst, r.cfgOperator.Exposure)
	exposureTemplateVars := exposure.templateVars(r.cfgOperator.KCP)
	ocmVars, err := ocmTemplateVars(inst.Spec.OCM)
	if err != nil {
		return nil, nil, err
	}
	baseServices := make(map[string]any)
	if err := injectServiceDefaults(baseServices); err != nil {
		return nil, nil, err
	}

	// Build template data for rendering templates in spec.Values
	templateData := make(map[string]any)
	for k, v := range exposureTemplateVars {
		templateData[k] = v
	}
	templateData["baseDomainWithPort"] = exposure.baseDomainWithPort()
	// Both Secret values and CR overrides support the existing template contexts.
	wrappedTemplateData := map[string]any{"Values": templateData}
	for k, v := range templateData {
		wrappedTemplateData[k] = v
	}

	// Extract services from PlatformMesh.spec.Values
	// spec.Values can either have services under a "services" key, or the entire spec.Values can be services
	var specServices map[string]any
	if len(inst.Spec.Values.Raw) > 0 {
		var specValues map[string]any
		if err := json.Unmarshal(inst.Spec.Values.Raw, &specValues); err != nil {
			return nil, nil, errors.Wrap(err, "Failed to parse PlatformMesh.spec.Values")
		}
		// Check if services are under a "services" key
		if services, ok := specValues["services"].(map[string]any); ok {
			specServices = services
		} else {
			// If no "services" key, treat the entire specValues as services (flat structure)
			specServices = specValues
		}

		// Render any template syntax in specServices before merging
		renderedServices, err := renderTemplatesInValue(specServices, wrappedTemplateData)
		if err != nil {
			return nil, nil, errors.Wrap(err, "Failed to render templates in PlatformMesh.spec.Values services")
		}
		if renderedMap, ok := renderedServices.(map[string]any); ok {
			specServices = renderedMap
		}
	}

	// Include services introduced only by spec.Values, while keeping their CR
	// overrides above the Secret values when the maps are merged below.
	if err := r.loadComponentServiceValues(ctx, inst, baseServices, specServices, wrappedTemplateData); err != nil {
		return nil, nil, err
	}
	if err := applyOIDCAuthentication(inst, baseServices, log); err != nil {
		return nil, nil, err
	}

	// Deep merge specServices into baseServices (specServices takes precedence)
	mergedServices, err := merge.MergeMaps(baseServices, specServices, log)
	if err != nil {
		return nil, nil, errors.Wrap(err, "Failed to merge services from PlatformMesh.spec.Values with service configuration services")
	}

	mergedServices, err = applyServiceEnablement(mergedServices, inst.Spec.Services)
	if err != nil {
		return nil, nil, err
	}

	if err := configureAuthorizationRollout(inst, mergedServices); err != nil {
		return nil, nil, err
	}

	// Validate before operator-owned values override explicit configuration.
	if conflicts := featureToggleConflicts(inst, mergedServices); len(conflicts) > 0 {
		return nil, nil, errors.New("Configuration enables what a feature toggle disables: %s", strings.Join(conflicts, ", "))
	}
	if conflicts := iamUsernameConflicts(inst, mergedServices); len(conflicts) > 0 {
		return nil, nil, errors.New("iam-service with idm.provider none assigns roles to email addresses, so kcp must name users by email without a prefix (set by spec.authentication.oidc, spec.values or the services Secret): %s", strings.Join(conflicts, ", "))
	}

	// Inject operator-owned chart inputs.
	mergedServices, err = injectHelmValues(mergedServices, buildHelmValues(inst, r.cfgOperator), log)
	if err != nil {
		return nil, nil, err
	}
	mergedServices, err = injectInfraFeatureOverrides(mergedServices, buildInfraFeatureOverrides(inst), log)
	if err != nil {
		return nil, nil, err
	}

	componentsNamespace := inst.Namespace

	// Drop dependencies on switched-off components: they are never rendered, so Flux would
	// hold the dependent release in DependencyNotReady forever. Also keeps calculateSyncWaves
	// below from ordering against a service that does not exist.
	disabled := disabledHelmReleases(mergedServices, componentsNamespace)
	pruneDisabledDependencies(mergedServices, disabled, componentsNamespace, log)

	// Put the merged services back into values
	values := make(map[string]any)
	values["services"] = mergedServices
	values["ocm"] = ocmVars

	// Root data passed to component gotemplates
	data := map[string]any{
		"values":              values,
		"releaseNamespace":    inst.Namespace,
		"deploymentNamespace": componentsNamespace,
	}

	// Add kubeConfig fields for remote PlatformMesh support
	data["kubeConfigEnabled"] = r.cfgOperator.RemoteRuntime.IsEnabled()
	if r.cfgOperator.RemoteRuntime.IsEnabled() {
		data["kubeConfigSecretName"] = r.cfgOperator.RemoteRuntime.InfraSecretName
		data["kubeConfigSecretKey"] = r.cfgOperator.RemoteRuntime.InfraSecretKey
	}

	deploymentTech := r.cfgOperator.Infra.GetDeploymentTechnology()
	data["deploymentTechnology"] = deploymentTech

	// Calculate sync waves for ArgoCD Applications based on dependsOn
	if deploymentTech == deploymentTechArgoCD {
		if err := calculateSyncWaves(mergedServices); err != nil {
			log.Warn().Err(err).Msg("Failed to calculate sync waves, continuing without sync wave annotations")
		}
	}

	for k, v := range exposureTemplateVars {
		data[k] = v
	}
	data["baseDomainWithPort"] = exposure.baseDomainWithPort()

	return data, disabled, nil
}

// calculateSyncWaves calculates ArgoCD sync waves based on dependsOn relationships
// Services with no dependencies get wave 0, services depending on wave N get wave N+1
func calculateSyncWaves(services map[string]any) error {
	if services == nil {
		return nil
	}

	// Build dependency graph: service -> list of dependencies
	dependencies := make(map[string][]string)
	serviceNames := make([]string, 0)

	// First pass: collect all services and their dependencies
	for serviceName, serviceConfig := range services {
		serviceStr := serviceName
		serviceNames = append(serviceNames, serviceStr)
		dependencies[serviceStr] = []string{}

		config, _ := serviceConfig.(map[string]any)

		// Check if service has dependsOn
		dependsOn, found := config["dependsOn"]
		if !found {
			continue
		}

		// dependsOn can be a slice of maps with "name" and optional "namespace"
		dependsOnSlice, _ := dependsOn.([]any)

		for _, dep := range dependsOnSlice {
			depMap, ok := dep.(map[string]any)
			if !ok {
				continue
			}

			depName, ok := depMap["name"].(string)
			if !ok || depName == "" {
				continue
			}

			// Add dependency (using service name as-is, assuming same namespace unless specified)
			dependencies[serviceStr] = append(dependencies[serviceStr], depName)
		}
	}

	// First, collect user-configured syncWave values (from PlatformMesh.spec.Values)
	// These should be preserved and not overwritten by automatic calculation
	userConfiguredSyncWaves := make(map[string]int)
	for serviceName, serviceConfig := range services {
		config, _ := serviceConfig.(map[string]any)

		// Check if syncWave is already configured by the user
		if syncWaveVal, found := config["syncWave"]; found {
			switch v := syncWaveVal.(type) {
			case int:
				userConfiguredSyncWaves[serviceName] = v
			case int64:
				userConfiguredSyncWaves[serviceName] = int(v)
			case float64:
				// JSON numbers unmarshal as float64
				userConfiguredSyncWaves[serviceName] = int(v)
			}
		}
	}

	// Calculate sync waves using iterative approach
	// Services with no dependencies get wave 0
	// Services depending on wave N services get wave N+1
	syncWaves := make(map[string]int)

	// Initialize all services to wave 0, or use user-configured value if present
	for _, serviceName := range serviceNames {
		if userWave, exists := userConfiguredSyncWaves[serviceName]; exists {
			syncWaves[serviceName] = userWave
		} else {
			syncWaves[serviceName] = 0
		}
	}

	// Calculate waves iteratively until no changes (handles dependencies)
	// Maximum iterations to prevent infinite loops (should be <= number of services)
	maxIterations := len(serviceNames) + 1
	for range maxIterations {
		changed := false
		for _, serviceName := range serviceNames {
			deps := dependencies[serviceName]
			if len(deps) == 0 {
				// No dependencies, stays at wave 0
				continue
			}

			// Find max wave of all valid dependencies
			maxDepWave := -1
			hasValidDeps := false
			for _, depName := range deps {
				depWave, depExists := syncWaves[depName]
				if !depExists {
					// Dependency not found in services, ignore it
					continue
				}
				hasValidDeps = true
				if depWave > maxDepWave {
					maxDepWave = depWave
				}
			}

			if hasValidDeps {
				// Set this service's wave to max dependency wave + 1
				newWave := maxDepWave + 1
				// Only update if not user-configured (preserve user-configured values)
				// Dependencies will still be respected because we use syncWaves (which includes user values) for dependency calculation
				if _, isUserConfigured := userConfiguredSyncWaves[serviceName]; !isUserConfigured {
					currentWave := syncWaves[serviceName]
					if currentWave < newWave {
						syncWaves[serviceName] = newWave
						changed = true
					}
				}
			}
		}

		if !changed {
			// No more changes, we're done
			break
		}
	}

	// Add sync wave to each service config
	// Only overwrite if not user-configured, otherwise preserve user value
	// Note: ignoreDifferences is also preserved from the service configuration
	// and will be available in the config for use in templates
	for serviceName, serviceConfig := range services {
		config, ok := serviceConfig.(map[string]any)
		if !ok || config == nil {
			// Skip non-map service configs
			continue
		}
		if _, isUserConfigured := userConfiguredSyncWaves[serviceName]; isUserConfigured {
			// Keep user-configured value, but still respect dependencies if needed
			// For user-configured values, we keep them as-is
			continue
		}

		wave, exists := syncWaves[serviceName]
		if !exists {
			// Service not in syncWaves map, default to wave 0
			wave = 0
		}

		// Set syncWave field (only if not user-configured)
		config["syncWave"] = wave

		// ignoreDifferences is preserved from the service configuration
		// It is already in the config map from the merged services, so no explicit
		// handling is needed here - it will be available in templates via $config.ignoreDifferences
	}

	return nil
}

// renderTemplatesInValue recursively traverses a value (map, slice, or string) and renders
// any Go text/template expressions found in string values. Non-string values pass through unchanged.
//
// Template expressions use standard Go template syntax with access to templateData via dot notation.
// If a string does not contain "{{" and "}}", it is returned as-is. If template parsing or execution
// fails, the original string is returned without error to handle intentional non-template braces.
//
// Examples:
//
//	templateData := map[string]interface{}{
//	    "namespace": "prod",
//	    "config": map[string]interface{}{
//	        "clusterName": "cluster-1",
//	        "syncWave":    "10",
//	    },
//	}
//
//	// String with template → rendered
//	renderTemplatesInValue("ns-{{ .namespace }}", templateData)
//	// Returns: "ns-prod", nil
//
//	// Nested map access
//	renderTemplatesInValue("wave-{{ .config.syncWave }}", templateData)
//	// Returns: "wave-10", nil
//
//	// Map values are recursively rendered
//	renderTemplatesInValue(map[string]interface{}{
//	    "name": "{{ .config.clusterName }}",
//	    "port": 8080,
//	}, templateData)
//	// Returns: map[string]interface{}{"name": "cluster-1", "port": 8080}, nil
//
//	// Slice values are recursively rendered
//	renderTemplatesInValue([]interface{}{"{{ .namespace }}", "static"}, templateData)
//	// Returns: []interface{}{"prod", "static"}, nil
//
//	// Non-template strings pass through
//	renderTemplatesInValue("plain-text", templateData)
//	// Returns: "plain-text", nil
//
//	// Non-string types pass through unchanged
//	renderTemplatesInValue(42, templateData)
//	// Returns: 42, nil
func renderTemplatesInValue(v any, templateData map[string]any) (any, error) {
	switch val := v.(type) {
	case map[string]any:
		// Create a copy to avoid modifying the original during iteration
		result := make(map[string]any)
		for k, item := range val {
			rendered, err := renderTemplatesInValue(item, templateData)
			if err != nil {
				return nil, err
			}
			result[k] = rendered
		}
		return result, nil
	case []any:
		// Create a new slice with rendered values
		result := make([]any, len(val))
		for i, item := range val {
			rendered, err := renderTemplatesInValue(item, templateData)
			if err != nil {
				return nil, err
			}
			result[i] = rendered
		}
		return result, nil
	case string:
		// Check if the string contains template syntax
		if strings.Contains(val, "{{") && strings.Contains(val, "}}") {
			// Parse and render the template
			parsed, err := template.New("value").Funcs(templateFuncMap()).Parse(val)
			if err != nil {
				// If parsing fails, it might not be a valid template, so return the original value
				return val, nil //nolint:nilerr
			}
			var buf bytes.Buffer
			if err := parsed.Execute(&buf, templateData); err != nil {
				// If execution fails, return the original value (don't error, might be intentional)
				return val, nil //nolint:nilerr
			}
			return buf.String(), nil
		}
		return val, nil
	default:
		return val, nil
	}
}

// mergeImageVersionsIntoHelmValues reads the ImageVersionStore for the given Application and
// merges any Resource-managed image versions into the object's spec.source.helm.values YAML string.
func (r *DeploymentSubroutine) mergeImageVersionsIntoHelmValues(obj map[string]any, appName, namespace string, log *logger.Logger) {
	if r.imageVersionStore == nil {
		return
	}
	versions := r.imageVersionStore.Get(namespace, appName)
	if len(versions) == 0 {
		return
	}

	spec, _ := obj["spec"].(map[string]any)
	source, _ := spec["source"].(map[string]any)
	helm, _ := source["helm"].(map[string]any)
	if helm == nil {
		helm = map[string]any{}
		source["helm"] = helm
	}
	valuesStr, _ := helm["values"].(string)

	updatedYAML, err := SetHelmValues(valuesStr, versions)
	if err != nil {
		log.Warn().Err(err).Str("application", appName).Msg("Failed to merge image versions into helm values")
		return
	}

	for _, iv := range versions {
		log.Debug().Str("application", appName).Str("path", iv.Path).Str("version", iv.Version).Msg("Merged Resource image version into helm values")
	}
	helm["values"] = updatedYAML
}

// renderAndApplyInfraTemplates renders all templates in gotemplates/infra/infra and applies them.
// Returns the HelmReleases it rendered.
// A non-nil gate holds back HelmReleases whose inputs are not resolved yet.
func (r *DeploymentSubroutine) renderAndApplyInfraTemplates(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, templateVars apiextensionsv1.JSON, gate *rolloutGate) (renderedReleases, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	tmplVars, err := r.buildInfraTemplateVars(ctx, inst, templateVars, r.cfgOperator)
	if err != nil {
		log.Error().Err(err).Msg("Failed to build infrastructure template variables")
		return renderedReleases{}, err
	}

	deploymentTech, _ := tmplVars["deploymentTechnology"].(string)
	deploymentTech = strings.ToLower(deploymentTech)

	skipFile := deploymentTechFileFilter(deploymentTech, log)
	rendered := renderedReleases{keys: make(map[string]struct{})}
	rendered.namespace, _ = tmplVars["helmReleaseNamespace"].(string)
	postProcess := r.infraManifestPostProcess(ctx, log, rendered.keys, gate)

	err = r.renderAndApplyTemplates(ctx, "infra/infra", tmplVars, r.clientInfra, log, "infra", skipFile, postProcess)
	return rendered, err
}

// renderAndApplyRuntimeTemplates renders all templates in gotemplates/infra/runtime and applies them.
// The directory contains two types of objects:
//   - OCM Resource objects (delivery.ocm.software/v1alpha1) → applied to the runtime cluster, where
//     the OCM controller processes them and updates their status (version, imageReference, etc.)
//   - FluxCD HelmRelease objects (helm.toolkit.fluxcd.io) → applied to the infra cluster, where
//     FluxCD runs and deploys workloads to the runtime cluster via kubeConfig
//
// In single-cluster deployments clientInfra == clientRuntime so the routing is transparent.
//
// Each OCM Resource is stamped with release (see stampReleaseFence), and the
// "namespace/name" keys of the rendered Resources are returned. Without
// applyResources the Resources are only rendered, not applied.
func (r *DeploymentSubroutine) renderAndApplyRuntimeTemplates(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, templateVars apiextensionsv1.JSON, release string, applyResources bool) (map[string]struct{}, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	tmplVars, err := r.buildRuntimeTemplateVars(ctx, inst, templateVars)
	if err != nil {
		log.Error().Err(err).Msg("Failed to build template variables for runtime templates")
		return nil, err
	}

	renderedResources := make(map[string]struct{})

	// Route each rendered object to the correct cluster client based on its GVK.
	// OCM Resources → runtime cluster (OCM controller lives there).
	// Everything else (FluxCD HelmReleases, etc.) → infra cluster.
	routingPostProcess := func(ctx context.Context, obj *unstructured.Unstructured) error {
		targetClient := r.clientInfra
		if obj.GetAPIVersion() == "delivery.ocm.software/v1alpha1" && obj.GetKind() == "Resource" {
			targetClient = r.clientRuntime
			if err := stampReleaseFence(obj, release); err != nil {
				return err
			}
			renderedResources[helmReleaseKey(obj.GetNamespace(), obj.GetName())] = struct{}{}
			if !applyResources {
				return nil
			}
		}
		return targetClient.Patch(ctx, obj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(fieldManagerDeployment), ctrlruntimeclient.ForceOwnership) //nolint:staticcheck // Apply via Patch is required for unstructured objects
	}

	// Use clientInfra as default (it will be overridden per-object by routingPostProcess).
	// We pass a no-op postProcessObj and handle the actual Apply inside routingPostProcess.
	err = r.renderAndApplyTemplatesWithRouter(ctx, "infra/runtime", tmplVars, log, "runtime", nil, routingPostProcess)
	return renderedResources, err
}

// renderAndApplyComponentsInfraTemplates renders gotemplates/components/infra with service configuration
// and applies the resulting manifests to the infra cluster.
// Returns the HelmReleases it rendered.
// A non-nil gate holds back HelmReleases whose inputs are not resolved yet.
func (r *DeploymentSubroutine) renderAndApplyComponentsInfraTemplates(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, gate *rolloutGate) (renderedReleases, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	tmplVars, _, err := r.buildComponentsTemplateVars(ctx, inst)
	if err != nil {
		log.Error().Err(err).Msg("Failed to build components template data for infra")
		return renderedReleases{}, err
	}
	if err := r.ensureInfraCredentials(ctx, inst, tmplVars); err != nil {
		return renderedReleases{}, err
	}

	deploymentTech, _ := tmplVars["deploymentTechnology"].(string)
	deploymentTech = strings.ToLower(deploymentTech)

	skipFile := deploymentTechFileFilter(deploymentTech, log)
	rendered := renderedReleases{keys: make(map[string]struct{})}
	rendered.namespace, _ = tmplVars["deploymentNamespace"].(string)
	postProcess := r.infraManifestPostProcess(ctx, log, rendered.keys, gate)

	err = r.renderAndApplyTemplates(ctx, "components/infra", tmplVars, r.clientInfra, log, "components-infra", skipFile, postProcess)
	return rendered, err
}

// renderAndApplyComponentsRuntimeTemplates renders gotemplates/components/runtime with service configuration
// and applies the resulting manifests to the runtime cluster (OCM Resources), each stamped with
// release (see stampReleaseFence). Returns the "namespace/name" keys of the rendered Resources.
// Without applyResources they are only rendered, not applied.
func (r *DeploymentSubroutine) renderAndApplyComponentsRuntimeTemplates(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh, release string, applyResources bool) (map[string]struct{}, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	tmplVars, _, err := r.buildComponentsTemplateVars(ctx, inst)
	if err != nil {
		log.Error().Err(err).Msg("Failed to build components template data for runtime")
		return nil, err
	}

	renderedResources := make(map[string]struct{})

	stamp := func(_ context.Context, obj *unstructured.Unstructured) error {
		if err := stampReleaseFence(obj, release); err != nil {
			return err
		}
		renderedResources[helmReleaseKey(obj.GetNamespace(), obj.GetName())] = struct{}{}
		if !applyResources {
			return errSkipObject
		}
		return nil
	}
	err = r.renderAndApplyTemplates(ctx, "components/runtime", tmplVars, r.clientRuntime, log, "components-runtime", nil, stamp)
	return renderedResources, err
}

func (r *DeploymentSubroutine) createKCPWebhookSecret(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh) error {
	log := logger.LoadLoggerFromContext(ctx)
	operatorCfg := pmconfig.LoadConfigFromContext(ctx).(config.OperatorConfig)
	webhookSecret := operatorCfg.Subroutines.Deployment.AuthorizationWebhookSecretName
	_, err := GetSecret(r.clientRuntime, webhookSecret, inst.Namespace)
	if err != nil && !apierrors.IsNotFound(err) {
		log.Error().Err(err).Str("secret", webhookSecret).Str("namespace", inst.Namespace).Msg("Failed to get kcp webhook secret")
		return err
	}
	if err == nil {
		return nil
	}

	// Continue to create the secret
	obj, err := unstructuredFromFS(r.k8sManifests, kcpWebhookSecretManifest, map[string]any{}, log)
	if err != nil {
		return err
	}
	obj.SetNamespace(inst.Namespace)

	// Apply the secret using SSA (idempotent - creates if not exists, updates if exists)
	if err := r.clientRuntime.Patch(ctx, &obj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(fieldManagerDeployment), ctrlruntimeclient.ForceOwnership); err != nil { //nolint:staticcheck // Apply via Patch is required for unstructured objects
		return err
	}
	return nil
}

// kcpWebhookServers returns the server of every cluster in the kubeconfig
// of the kcp webhook secret manifest, keyed by cluster name.
func (r *DeploymentSubroutine) kcpWebhookServers(log *logger.Logger) (map[string]string, error) {
	obj, err := unstructuredFromFS(r.k8sManifests, kcpWebhookSecretManifest, map[string]any{}, log)
	if err != nil {
		return nil, err
	}
	raw, found, err := unstructured.NestedString(obj.Object, "stringData", "kubeconfig")
	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig of %s: %w", kcpWebhookSecretManifest, err)
	}
	if !found {
		return nil, fmt.Errorf("kubeconfig not found in %s", kcpWebhookSecretManifest)
	}
	kubeconfig, err := clientcmd.Load([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig of %s: %w", kcpWebhookSecretManifest, err)
	}

	servers := make(map[string]string, len(kubeconfig.Clusters))
	for name, cluster := range kubeconfig.Clusters {
		if cluster != nil {
			servers[name] = cluster.Server
		}
	}
	return servers, nil
}

func (r *DeploymentSubroutine) updateKcpWebhookSecret(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh) (subroutines.Result, error) {
	log := logger.LoadLoggerFromContext(ctx)
	operatorCfg := pmconfig.LoadConfigFromContext(ctx).(config.OperatorConfig)

	// Retrieve the ca.crt from the pm-openfga-authz-webhook-cert secret
	caSecretName := operatorCfg.Subroutines.Deployment.AuthorizationWebhookSecretCAName
	webhookCertSecret, err := GetSecret(r.clientRuntime, caSecretName, inst.Namespace)
	if err != nil {
		if apierrors.IsNotFound(err) {
			log.Info().Str("name", caSecretName).Msg("Webhook secret does not exist")
			return subroutines.OKWithRequeue(DefaultRequeueInterval), nil
		}
		log.Error().Err(err).Str("secret", caSecretName).Str("namespace", inst.Namespace).Msg("Failed to get webhook cert secret")
		return subroutines.OK(), err
	}

	caCrt, ok := webhookCertSecret.Data["ca.crt"]
	if !ok || len(caCrt) == 0 {
		err := fmt.Errorf("ca.crt not found or empty in secret %s/%s", inst.Namespace, caSecretName)
		log.Error().Err(err).Msg("ca.crt missing from webhook cert secret")
		return subroutines.OK(), err
	}

	// A self-signed certificate is left over from before the CA issuer and is about to be
	// reissued, so check again soon to sync the new CA.
	issuedResult := subroutines.OK()
	if bytes.Equal(caCrt, webhookCertSecret.Data["tls.crt"]) {
		log.Info().Str("name", caSecretName).Msg("Webhook certificate is not yet issued by the CA issuer")
		issuedResult = subroutines.OKWithRequeue(DefaultRequeueInterval)
	}

	// Get the kcp-webhook-secret
	webhookSecret := operatorCfg.Subroutines.Deployment.AuthorizationWebhookSecretName
	kcpWebhookSecret, err := GetSecret(r.clientRuntime, webhookSecret, inst.Namespace)
	if err != nil {
		log.Error().Err(err).Str("secret", webhookSecret).Str("namespace", inst.Namespace).Msg("Failed to get kcp webhook secret")
		return subroutines.OK(), err
	}

	// Get the kubeconfig from the secret
	kubeconfigData, ok := kcpWebhookSecret.Data["kubeconfig"]
	if !ok || len(kubeconfigData) == 0 {
		err := fmt.Errorf("kubeconfig not found or empty in secret %s/%s", inst.Namespace, webhookSecret)
		log.Error().Err(err).Msg("kubeconfig missing from kcp webhook secret")
		return subroutines.OK(), err
	}

	// Parse the kubeconfig using clientcmd utilities
	kubeconfig, err := clientcmd.Load(kubeconfigData)
	if err != nil {
		log.Error().Err(err).Msg("Failed to load kubeconfig")
		return subroutines.OK(), err
	}

	servers, err := r.kcpWebhookServers(log)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the servers of the kcp webhook secret manifest")
		return subroutines.OK(), err
	}

	// Update the certificate-authority-data in all clusters only if it actually changed
	updated := false
	for clusterName, cluster := range kubeconfig.Clusters {
		if cluster != nil && !bytes.Equal(cluster.CertificateAuthorityData, caCrt) {
			cluster.CertificateAuthorityData = caCrt
			kubeconfig.Clusters[clusterName] = cluster
			updated = true
			log.Debug().Str("cluster", clusterName).Msg("Updated certificate-authority-data in cluster")
		}
		// The secret is only created when missing, so an existing one keeps the server it was created with.
		if server, ok := servers[clusterName]; ok && cluster != nil && cluster.Server != server {
			cluster.Server = server
			updated = true
			log.Debug().Str("cluster", clusterName).Str("server", server).Msg("Updated server in cluster")
		}
	}

	if !updated {
		log.Debug().Msg("certificate-authority-data is already up to date in kcp-webhook-secret, skipping update")
		return issuedResult, nil
	}

	// Marshal the updated kubeconfig back to YAML using clientcmd
	updatedKubeconfigData, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		log.Error().Err(err).Msg("Failed to write updated kubeconfig")
		return subroutines.OK(), err
	}

	// Update the secret with the new kubeconfig
	kcpWebhookSecret.Data["kubeconfig"] = updatedKubeconfigData

	// Clear managedFields before applying with SSA (required for SSA)
	kcpWebhookSecret.SetManagedFields(nil)

	// Apply the updated secret using SSA
	err = r.clientRuntime.Patch(ctx, kcpWebhookSecret, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(fieldManagerDeployment), ctrlruntimeclient.ForceOwnership) //nolint:staticcheck // Apply via Patch is required for unstructured objects
	if err != nil {
		log.Error().Err(err).Str("secret", webhookSecret).Str("namespace", operatorCfg.KCP.Namespace).Msg("Failed to update kcp webhook secret")
		return subroutines.OK(), err
	}

	log.Info().Str("secret", webhookSecret).Str("namespace", operatorCfg.KCP.Namespace).Msg("Successfully updated kcp webhook secret with new certificate-authority-data")

	// Delete all kcp pods so they pick up the new webhook secret
	log.Info().Msg("kcp-webhook-secret was updated, deleting kcp pods to pick up new certificate-authority-data")
	if oErr := r.deleteKcpPods(ctx, operatorCfg.KCP.Namespace); oErr != nil {
		return subroutines.OK(), oErr
	}

	return issuedResult, nil
}

// deleteKcpPods deletes all pods with label app.kubernetes.io/name=kcp in the given namespace
// so they restart and pick up updated secrets.
func (r *DeploymentSubroutine) deleteKcpPods(ctx context.Context, namespace string) error {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	podList := &corev1.PodList{}
	labelSelector := labels.SelectorFromSet(labels.Set{"app.kubernetes.io/name": "kcp"})
	if err := r.clientRuntime.List(ctx, podList, &ctrlruntimeclient.ListOptions{
		LabelSelector: labelSelector,
		Namespace:     namespace,
	}); err != nil {
		log.Error().Err(err).Str("namespace", namespace).Msg("Failed to list kcp pods")
		return err
	}

	for i := range podList.Items {
		pod := &podList.Items[i]
		log.Info().Str("pod", pod.Name).Str("namespace", pod.Namespace).Msg("Deleting kcp pod")
		if err := r.clientRuntime.Delete(ctx, pod); err != nil {
			if !apierrors.IsNotFound(err) {
				log.Error().Err(err).Str("pod", pod.Name).Msg("Failed to delete kcp pod")
				return err
			}
		}
	}

	log.Info().Int("count", len(podList.Items)).Str("namespace", namespace).Msg("Deleted kcp pods")
	return nil
}

func getHelmRelease(ctx context.Context, client ctrlruntimeclient.Client, releaseName string, releaseNamespace string) (*unstructured.Unstructured, error) {
	kcpRelease := &unstructured.Unstructured{}
	kcpRelease.SetGroupVersionKind(schema.GroupVersionKind{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"})
	err := client.Get(ctx, types.NamespacedName{Name: releaseName, Namespace: releaseNamespace}, kcpRelease)
	if err != nil {
		if apierrors.IsNotFound(err) {
			log.Info().Msgf("%s/%s Release not found, waiting for it to be created", releaseName, releaseNamespace)
			return nil, nil
		}
		log.Error().Err(err).Msgf("Failed to get %s/%s Release", releaseName, releaseNamespace)
		return nil, err
	}
	return kcpRelease, nil
}

// getDeploymentResource gets either a FluxCD HelmRelease or ArgoCD Application based on deploymentTechnology
func getDeploymentResource(ctx context.Context, client ctrlruntimeclient.Client, resourceName string, resourceNamespace string, deploymentTech string) (*unstructured.Unstructured, error) {
	deploymentTech = strings.ToLower(deploymentTech)
	obj := &unstructured.Unstructured{}

	if deploymentTech == deploymentTechArgoCD {
		obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "argoproj.io", Version: "v1alpha1", Kind: "Application"})
	} else {
		// Default to FluxCD
		obj.SetGroupVersionKind(schema.GroupVersionKind{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease"})
	}

	err := client.Get(ctx, types.NamespacedName{Name: resourceName, Namespace: resourceNamespace}, obj)
	if err != nil {
		if apierrors.IsNotFound(err) {
			log.Info().Str("deploymentTechnology", deploymentTech).Msgf("%s/%s resource not found, waiting for it to be created", resourceName, resourceNamespace)
			return nil, fmt.Errorf("%s/%s resource not found, waiting for it to be created", resourceName, resourceNamespace)
		}
		log.Error().Err(err).Str("deploymentTechnology", deploymentTech).Msgf("Failed to get %s/%s resource", resourceName, resourceNamespace)
		return nil, err
	}
	return obj, nil
}

func isCRDEstablished(ctx context.Context, c ctrlruntimeclient.Client, name string) (bool, error) {
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   "apiextensions.k8s.io",
		Version: "v1",
		Kind:    "CustomResourceDefinition",
	})
	if err := c.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	return matchesConditionWithStatus(crd, "Established", "True"), nil
}

func (r *DeploymentSubroutine) hasIstioProxyInjected(ctx context.Context, labelSelector, namespace string) (bool, *unstructured.Unstructured, error) {
	pods := &unstructured.UnstructuredList{}
	pods.SetGroupVersionKind(schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"})
	err := r.clientInfra.List(ctx, pods, &ctrlruntimeclient.ListOptions{
		LabelSelector: labels.SelectorFromSet(labels.Set{"app": labelSelector}),
		Namespace:     namespace,
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to list pods with label selector: " + labelSelector)
		return false, nil, err
	}

	if len(pods.Items) > 0 {
		pod := pods.Items[0]
		spec, _ := pod.Object["spec"].(map[string]any)
		// It is possible to have istio-proxy as an initContainer or a regular container
		if initContainersInt, ok := spec["initContainers"]; ok {
			initContainers, _ := initContainersInt.([]any)
			log.Debug().Str("pod", pod.GetName()).Msgf("Found %d initContainers in pod", len(initContainers))
			for _, container := range initContainers {
				containerMap, _ := container.(map[string]any)
				name, _ := containerMap["name"].(string)
				log.Debug().Msgf("Container name: %s", name)
				if name == "istio-proxy" {
					log.Info().Msgf("Found Istio proxy container: %s", containerMap["image"])
					return true, &pod, nil
				}
			}
		}
		if containersInt, ok := spec["containers"]; ok {
			containers, _ := containersInt.([]any)
			log.Debug().Str("pod", pod.GetName()).Msgf("Found %d containers in pod", len(containers))
			for _, container := range containers {
				containerMap, _ := container.(map[string]any)
				name, _ := containerMap["name"].(string)
				log.Debug().Msgf("Container name: %s", name)
				if name == "istio-proxy" {
					log.Info().Msgf("Found Istio proxy container: %s", containerMap["image"])
					return true, &pod, nil
				}
			}
		}
		log.Info().Msgf("Istio proxy containers not found")
		return false, &pod, nil
	}

	return false, nil, errors.New("pod not found")
}

func (r *DeploymentSubroutine) manageAuthorizationWebhookSecrets(ctx context.Context, inst *pmcorev1alpha1.PlatformMesh) (subroutines.Result, error) {
	// The serving certificate is signed by a long-lived CA, so renewing it keeps the CA that kcp trusts.
	for _, file := range []string{"selfsigned-issuer.yaml", "ca-cert.yaml", "ca-issuer.yaml", "webhook-cert.yaml"} {
		if err := applyManifestFromFileWithMergedValues(ctx, r.k8sManifests, "pm-openfga-authz-webhook/"+file, r.clientRuntime, map[string]any{}); err != nil {
			return subroutines.OK(), err
		}
	}

	// Prepare KCP Webhook secret
	oErr := r.createKCPWebhookSecret(ctx, inst)
	if oErr != nil {
		return subroutines.OK(), oErr
	}

	// Update KCP Webhook secret with the latest CA bundle
	return r.updateKcpWebhookSecret(ctx, inst)
}

func applyManifestFromFileWithMergedValues(ctx context.Context, fsys fs.FS, path string, k8sClient ctrlruntimeclient.Client, templateData map[string]any) error {
	log := logger.LoadLoggerFromContext(ctx)

	obj, err := unstructuredFromFS(fsys, path, templateData, log)
	if err != nil {
		return err
	}

	err = k8sClient.Patch(ctx, &obj, ctrlruntimeclient.Apply, ctrlruntimeclient.FieldOwner(fieldManagerDeployment), ctrlruntimeclient.ForceOwnership) //nolint:staticcheck // Apply via Patch is required for unstructured objects
	if err != nil {
		return errors.Wrap(err, "Failed to apply manifest file: %s (%s/%s)", path, obj.GetKind(), obj.GetName())
	}
	return nil
}
