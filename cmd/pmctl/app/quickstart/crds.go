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
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/kube"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apiextensionsscheme "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/scheme"
	apiextensionstyped "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/typed/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

// upgradeCRDs reconciles definitions from the chart and its enabled dependencies.
func upgradeCRDs(ctx context.Context, cfg *action.Configuration, chrt *chart.Chart, values map[string]any) error {
	if err := chartutil.ProcessDependenciesWithMerge(chrt, values); err != nil {
		return fmt.Errorf("resolving chart dependencies: %w", err)
	}
	definitions := chrt.CRDObjects()
	if len(definitions) == 0 {
		return nil
	}
	config, err := cfg.RESTClientGetter.ToRESTConfig()
	if err != nil {
		return fmt.Errorf("loading CRD client configuration: %w", err)
	}
	client, err := apiextensionsclient.NewForConfig(config)
	if err != nil {
		return fmt.Errorf("creating CRD client: %w", err)
	}
	var resources kube.ResourceList
	for _, definition := range definitions {
		built, err := cfg.KubeClient.Build(bytes.NewReader(definition.File.Data), false)
		if err != nil {
			return fmt.Errorf("loading CRD %s: %w", definition.Name, err)
		}
		for _, resource := range built {
			var crd apiextensionsv1.CustomResourceDefinition
			if err := apiextensionsscheme.Scheme.Convert(resource.Object, &crd, nil); err != nil {
				return fmt.Errorf("decoding CRD %s: %w", resource.Name, err)
			}
			if err := reconcileCRD(ctx, client.ApiextensionsV1().CustomResourceDefinitions(), &crd); err != nil {
				return fmt.Errorf("applying CRD %s: %w", crd.Name, err)
			}
		}
		resources = append(resources, built...)
	}
	if err := cfg.KubeClient.Wait(resources, time.Minute); err != nil {
		return fmt.Errorf("waiting for CRDs to be established: %w", err)
	}
	return refreshDiscovery(cfg)
}

func refreshDiscovery(cfg *action.Configuration) error {
	discovery, err := cfg.RESTClientGetter.ToDiscoveryClient()
	if err != nil {
		return fmt.Errorf("loading discovery client: %w", err)
	}
	discovery.Invalidate()
	mapper, err := cfg.RESTClientGetter.ToRESTMapper()
	if err != nil {
		return fmt.Errorf("loading REST mapper: %w", err)
	}
	if resettable, ok := mapper.(meta.ResettableRESTMapper); ok {
		resettable.Reset()
	}
	return nil
}

// reconcileCRD replaces the definition while preserving installation metadata.
func reconcileCRD(ctx context.Context, client apiextensionstyped.CustomResourceDefinitionInterface, desired *apiextensionsv1.CustomResourceDefinition) error {
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		current, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = client.Create(ctx, desired, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if equality.Semantic.DeepEqual(current.Spec, desired.Spec) {
			return nil
		}
		current.Spec = desired.Spec
		_, err = client.Update(ctx, current, metav1.UpdateOptions{})
		return err
	})
}
