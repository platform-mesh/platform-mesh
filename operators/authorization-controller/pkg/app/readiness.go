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

package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	"github.com/kcp-dev/sdk/apis/third_party/conditions/util/conditions"
)

func waitForWatches(ctx context.Context, scheme *runtime.Scheme, exports []exportSource, providers map[string]*pathaware.Provider, started []<-chan struct{}) error {
	for _, ready := range started {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ready:
		}
	}
	return wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		probe, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		for _, export := range exports {
			if err := exportWatchReady(probe, scheme, export, providers[export.name]); err != nil {
				ctrl.LoggerFrom(ctx).V(1).Info("Waiting for authorization watches", "export", export.slice, "reason", err.Error())
				return false, nil
			}
		}
		return true, nil
	})
}

func exportWatchReady(ctx context.Context, scheme *runtime.Scheme, export exportSource, provider *pathaware.Provider) error {
	issuer, err := ctrlruntimeclient.New(export.cfg, ctrlruntimeclient.Options{Scheme: scheme})
	if err != nil {
		return err
	}
	var slice kcpapisv1alpha1.APIExportEndpointSlice
	if err := issuer.Get(ctx, ctrlruntimeclient.ObjectKey{Name: export.slice}, &slice); err != nil {
		return err
	}
	if len(slice.Status.APIExportEndpoints) == 0 && export.name != "providers" {
		return fmt.Errorf("endpoint discovery has not completed")
	}
	// The providers export can have no consumers on a fresh installation.
	// The aggregate cache reports synced with zero shards. Check that the
	// provider has actually engaged each Ready binding on the advertised URLs
	// before trusting the synchronization state of its watched resources.
	for _, endpoint := range slice.Status.APIExportEndpoints {
		cfg := rest.CopyConfig(export.cfg)
		cfg.Host = strings.TrimSuffix(endpoint.URL, "/") + "/clusters/*"
		wildcard, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: scheme})
		if err != nil {
			return err
		}
		var bindings kcpapisv1alpha1.APIBindingList
		if err := wildcard.List(ctx, &bindings); err != nil {
			return err
		}
		for i := range bindings.Items {
			binding := &bindings.Items[i]
			if !conditions.IsTrue(binding, "Ready") {
				continue
			}
			if _, err := provider.Get(ctx, multicluster.ClusterName(logicalcluster.From(binding))); err != nil {
				return err
			}
		}
	}
	for _, object := range watchedResources(export.name) {
		informer, err := provider.GetAggregateInformer(object)
		if err != nil {
			return err
		}
		if !informer.HasSynced() {
			return fmt.Errorf("%T informer has not synced", object)
		}
	}
	return nil
}

func watchedResources(export string) []runtime.Object {
	switch export {
	case "assignments":
		return []runtime.Object{&rbacv1.ClusterRoleBinding{}, &rbacv1.RoleBinding{}, &rbacv1.ClusterRole{}}
	case "providers":
		return []runtime.Object{&pmprovidersv1alpha1.ProviderPermissions{}}
	case "policies":
		// The kube backend uses the core policy API.
		//nolint:staticcheck // the OpenFGA policy API is unavailable in kube mode
		return []runtime.Object{&pmcorev1alpha1.APIExportPolicy{}}
	default:
		return []runtime.Object{&pmcorev1alpha1.AccountInfo{}, &kcpapisv1alpha2.APIBinding{}, &kcpcorev1alpha1.LogicalCluster{}}
	}
}
