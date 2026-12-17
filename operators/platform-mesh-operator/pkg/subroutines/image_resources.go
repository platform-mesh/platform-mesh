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
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"

	"k8s.io/apimachinery/pkg/runtime"
)

// ServiceDefaults groups the deployment metadata and OCM images of a service.
type ServiceDefaults struct {
	ServiceName     pmcorev1alpha1.ServiceName `json:"serviceName"`
	External        bool                       `json:"external,omitempty"`
	HelmRepo        bool                       `json:"helmRepo,omitempty"`
	Suspend         bool                       `json:"suspend,omitempty"`
	SyncWave        int                        `json:"syncWave,omitempty"`
	DependsOn       []ServiceDependency        `json:"dependsOn,omitempty"`
	TargetNamespace string                     `json:"targetNamespace,omitempty"`
	ImageResources  []ImageResource            `json:"imageResources"`
}

// ServiceDependency names a service that must be ready before another service.
type ServiceDependency struct {
	Name pmcorev1alpha1.ServiceName `json:"name"`
}

// ImageResource describes an OCM image
type ImageResource struct {
	Name                  string                                `json:"name,omitempty"`
	Resource              string                                `json:"resource,omitempty"`
	ResourceName          string                                `json:"resourceName,omitempty"`
	ReferencePath         []pmcorev1alpha1.ReferencePathElement `json:"referencePath,omitempty"`
	AbsoluteReferencePath []pmcorev1alpha1.ReferencePathElement `json:"absoluteReferencePath,omitempty"`
	Labels                map[string]string                     `json:"labels,omitempty"`
	Annotations           ImageResourceAnnotations              `json:"annotations,omitempty"`
}

// ImageResourceAnnotations defines the OCM image mapping annotations.
type ImageResourceAnnotations struct {
	Repo      string `json:"repo,omitempty"`
	Artifact  string `json:"artifact,omitempty"`
	For       string `json:"for,omitempty"`
	Unsuspend string `json:"unsuspend,omitempty"` // Deprecated: ignored, HelmReleases are no longer suspended to wait for images.
	Path      string `json:"path,omitempty"`
	ImageRef  string `json:"image-ref,omitempty"`
}

// injectServiceDefaults creates default service configurations and fills missing metadata and images.
// Service enablement is supplied separately by PlatformMesh.spec.services.
func injectServiceDefaults(services map[string]any) error {
	for _, defaults := range DefaultImageResources {
		name := string(defaults.ServiceName)
		if _, exists := services[name]; !exists {
			services[name] = map[string]any{"values": map[string]any{}}
		}
		service, ok := services[name].(map[string]any)
		if !ok || service == nil {
			continue
		}
		if _, exists := service["external"]; !exists && defaults.External {
			service["external"] = defaults.External
		}
		if _, exists := service["helmRepo"]; !exists && defaults.HelmRepo {
			service["helmRepo"] = defaults.HelmRepo
		}
		if _, exists := service["suspend"]; !exists && defaults.Suspend {
			service["suspend"] = defaults.Suspend
		}
		if _, exists := service["syncWave"]; !exists && defaults.SyncWave != 0 {
			service["syncWave"] = defaults.SyncWave
		}
		if _, exists := service["targetNamespace"]; !exists && defaults.TargetNamespace != "" {
			service["targetNamespace"] = defaults.TargetNamespace
		}
		if _, exists := service["dependsOn"]; !exists && len(defaults.DependsOn) > 0 {
			dependencies := make([]any, 0, len(defaults.DependsOn))
			for _, dependency := range defaults.DependsOn {
				entry, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&dependency)
				if err != nil {
					return errors.Wrap(err, "Failed to serialize default service dependency for %s", defaults.ServiceName)
				}
				dependencies = append(dependencies, entry)
			}
			service["dependsOn"] = dependencies
		}
		if len(defaults.ImageResources) == 0 {
			continue
		}
		if _, ok := service["imageResources"]; ok {
			continue
		}
		resources := make([]any, 0, len(defaults.ImageResources))
		for _, image := range defaults.ImageResources {
			resource, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&image)
			if err != nil {
				return errors.Wrap(err, "Failed to serialize default image resource for %s", defaults.ServiceName)
			}
			resources = append(resources, resource)
		}
		service["imageResources"] = resources
	}
	return nil
}
