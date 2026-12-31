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
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"helm.sh/helm/v3/pkg/kube"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apiextensionsscheme "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/scheme"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// gatewayAPICRDs is the upstream Gateway API release the installation guide
// applies before the prerequisites chart. The bundled Traefik needs v1.7.0 or later.
const gatewayAPICRDs = "https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.7.1/standard-install.yaml"

// chartInstallsGatewayAPI reports whether the prerequisites chart installs the
// Gateway API CRDs itself, as releases up to 26.11 do.
func chartInstallsGatewayAPI(defaults map[string]any) bool {
	for _, path := range [][]string{
		{"gateway-api-crds", "enabled"},
		{"traefik-crds", "gatewayAPI"},
		{"traefik-crds", "gatewayAPIExperimental"},
	} {
		if enabled, _, _ := unstructured.NestedBool(defaults, path...); enabled {
			return true
		}
	}
	return false
}

// installGatewayAPICRDs applies the upstream Gateway API release.
func (h *helmClient) installGatewayAPICRDs(ctx context.Context) error {
	manifest, err := download(ctx, gatewayAPICRDs)
	if err != nil {
		return err
	}
	cfg, err := h.config()
	if err != nil {
		return err
	}
	config, err := cfg.RESTClientGetter.ToRESTConfig()
	if err != nil {
		return fmt.Errorf("loading CRD client configuration: %w", err)
	}
	client, err := apiextensionsclient.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("creating CRD client: %w", err)
	}
	built, err := cfg.KubeClient.Build(bytes.NewReader(manifest), false)
	if err != nil {
		return fmt.Errorf("loading %s: %w", gatewayAPICRDs, err)
	}
	var definitions kube.ResourceList
	for _, resource := range built {
		// The release also carries the admission policy that guards CRD downgrades.
		if resource.Mapping.GroupVersionKind.Kind != "CustomResourceDefinition" {
			if _, err := cfg.KubeClient.Create(kube.ResourceList{resource}); err != nil && !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("applying %s: %w", resource.Name, err)
			}
			continue
		}
		var crd apiextensionsv1.CustomResourceDefinition
		if err := apiextensionsscheme.Scheme.Convert(resource.Object, &crd, nil); err != nil {
			return fmt.Errorf("decoding CRD %s: %w", resource.Name, err)
		}
		if err := reconcileCRD(ctx, client.ApiextensionsV1().CustomResourceDefinitions(), &crd); err != nil {
			return fmt.Errorf("applying CRD %s: %w", crd.Name, err)
		}
		definitions = append(definitions, resource)
	}
	if err := cfg.KubeClient.Wait(definitions, time.Minute); err != nil {
		return fmt.Errorf("waiting for the Gateway API CRDs to be established: %w", err)
	}
	return refreshDiscovery(cfg)
}

func download(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}
