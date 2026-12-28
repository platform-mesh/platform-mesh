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

package controller

import (
	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	platformmeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/controller/filter"
	iclient "go.platform-mesh.io/pm-openfga-operator/internal/client"
	"go.platform-mesh.io/pm-openfga-operator/internal/fga"
	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"
	"go.platform-mesh.io/subroutines/conditions"
	"go.platform-mesh.io/subroutines/lifecycle"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

func SetupExternalResourceController(mgr mcmanager.Manager, cfg *platformmeshconfig.CommonServiceConfig, fgaClient openfgav1.OpenFGAServiceClient, clients iclient.KCPClientGetter, stores fga.StoreIDGetter) error {
	lc := lifecycle.New(mgr, "ExternalResourceReconciler", func() ctrlruntimeclient.Object {
		return &pmopenfgav1alpha1.ExternalResource{}
	}, subroutine.NewExternalResourceSubroutine(fgaClient, clients, stores)).WithConditions(conditions.NewManager())
	return mcbuilder.ControllerManagedBy(mgr).
		Named("externalresource").
		For(&pmopenfgav1alpha1.ExternalResource{}, WithClustersFromNamedProvider(config.ExternalProviderName, config.ProviderSeparator)).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: cfg.MaxConcurrentReconciles}).
		WithEventFilter(filter.DebugResourcesBehaviourPredicate(cfg.DebugLabelValue)).
		Complete(lc)
}
