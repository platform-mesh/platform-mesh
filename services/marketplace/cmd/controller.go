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

package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/marketplace/pkg/policy"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/providers/multi"

	"github.com/kcp-dev/multicluster-provider/apiexport"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// The APIExportEndpointSlices of the marketplace APIExports.
const (
	policiesEndpointSlice  = "marketplace.platform-mesh.io"
	tenantsEndpointSlice   = "tenants.marketplace.platform-mesh.io"
	providersEndpointSlice = "providers.marketplace.platform-mesh.io"
)

// The manager names a workspace <provider><separator><cluster ID>.
// Workspaces binding two of the exports are seen as two clusters.
const (
	policiesProvider  = "policies"
	tenantsProvider   = "tenants"
	providersProvider = "providers"
	separator         = "#"
)

const leaderElectionID = "marketplace-controller.platform-mesh.io"

var (
	controllerKubeconfig string
	leaderElect          bool
)

var controllerCmd = &cobra.Command{
	Use:   "controller",
	Short: "Write the RBAC the Policies ask for into the provider workspaces",
	RunE: func(*cobra.Command, []string) error {
		ctrl.SetLogger(klog.Background())
		cfg, err := clientcmd.BuildConfigFromFlags("", controllerKubeconfig)
		if err != nil {
			return fmt.Errorf("loading the kubeconfig: %w", err)
		}
		return runController(ctrl.SetupSignalHandler(), cfg)
	},
}

// runController blocks until ctx is done. cfg has to point at the workspace that holds the
// marketplace APIExportEndpointSlices.
func runController(ctx context.Context, cfg *rest.Config) error {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		clientgoscheme.AddToScheme,
		kcpapisv1alpha1.AddToScheme,
		kcpapisv1alpha2.AddToScheme,
		kcpcorev1alpha1.AddToScheme,
		pmmarketplacev1alpha1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			return fmt.Errorf("building the scheme: %w", err)
		}
	}

	policies, err := apiexport.New(cfg, policiesEndpointSlice, apiexport.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("building the provider for %s: %w", policiesEndpointSlice, err)
	}
	tenants, err := apiexport.New(cfg, tenantsEndpointSlice, apiexport.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("building the provider for %s: %w", tenantsEndpointSlice, err)
	}
	providers, err := apiexport.New(cfg, providersEndpointSlice, apiexport.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("building the provider for %s: %w", providersEndpointSlice, err)
	}
	all := multi.New(multi.Options{Separator: separator})
	for name, provider := range map[string]multicluster.Provider{
		policiesProvider:  policies,
		tenantsProvider:   tenants,
		providersProvider: providers,
	} {
		if err := all.AddProvider(name, provider); err != nil {
			return fmt.Errorf("adding the provider %s: %w", name, err)
		}
	}

	// The lease lives in the runtime (pod) cluster.
	var leaderElectionConfig *rest.Config
	if leaderElect {
		leaderElectionConfig, err = rest.InClusterConfig()
		if err != nil {
			return fmt.Errorf("loading the in-cluster config for leader election: %w", err)
		}
	}
	mgr, err := mcmanager.New(cfg, all, manager.Options{
		Scheme:                        scheme,
		LeaderElection:                leaderElect,
		LeaderElectionID:              leaderElectionID,
		LeaderElectionConfig:          leaderElectionConfig,
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		return fmt.Errorf("building the manager: %w", err)
	}

	reconciler := policy.NewReconciler(
		policies.Lister(),
		tenants.Lister(),
		providers.Lister(),
		func(ctx context.Context, name string) (ctrlruntimeclient.Client, error) {
			cl, err := providers.Get(ctx, multicluster.ClusterName(name))
			if err != nil {
				return nil, err
			}
			return cl.GetClient(), nil
		},
		func(ctx context.Context, name string) (ctrlruntimeclient.Client, error) {
			cl, err := policies.Get(ctx, multicluster.ClusterName(name))
			if err != nil {
				return nil, err
			}
			return cl.GetClient(), nil
		},
	)

	err = mcbuilder.ControllerManagedBy(mgr).
		Named("marketplace-policy").
		Watches(&pmmarketplacev1alpha1.Policy{}, sameRequest, mcbuilder.WithClusterFilter(fromProvider(policiesProvider))).
		Watches(&kcpcorev1alpha1.LogicalCluster{}, sameRequest, mcbuilder.WithClusterFilter(fromProvider(tenantsProvider))).
		Watches(&rbacv1.ClusterRole{}, sameRequest, mcbuilder.WithClusterFilter(fromProvider(providersProvider))).
		Watches(&rbacv1.ClusterRoleBinding{}, sameRequest, mcbuilder.WithClusterFilter(fromProvider(providersProvider))).
		Complete(reconciler)
	if err != nil {
		return fmt.Errorf("building the controller: %w", err)
	}

	if err := mgr.Start(ctx); err != nil {
		return fmt.Errorf("running the manager: %w", err)
	}
	return nil
}

// sameRequest turns every event into the same request, whatever its workspace and object.
// Events that arrive together then lead to one run, and no two runs overlap.
func sameRequest(multicluster.ClusterName, cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	return mchandler.TypedEnqueueRequestsFromMapFuncWithClusterPreservation(
		func(context.Context, ctrlruntimeclient.Object) []mcreconcile.Request {
			return []mcreconcile.Request{{}}
		},
	)
}

// fromProvider limits a watch to the workspaces of one provider.
func fromProvider(name string) mcbuilder.ClusterFilterFunc {
	return func(clusterName multicluster.ClusterName, _ cluster.Cluster) bool {
		return strings.HasPrefix(clusterName.String(), name+separator)
	}
}
