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

package contentconfiguration

import (
	"context"
	"path"

	"go.platform-mesh.io/extension-manager-operator/virtual-workspace/pkg/config"
	"go.platform-mesh.io/golang-commons/virtual-workspaces/apidefinition"
	"go.platform-mesh.io/golang-commons/virtual-workspaces/authorization"
	vwspath "go.platform-mesh.io/golang-commons/virtual-workspaces/path"
	"go.platform-mesh.io/golang-commons/virtual-workspaces/proxy"
	"go.platform-mesh.io/golang-commons/virtual-workspaces/storage"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapiserver "k8s.io/apiserver/pkg/server"

	"github.com/kcp-dev/client-go/dynamic"
	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpclientset "github.com/kcp-dev/sdk/client/clientset/versioned/cluster"
	"github.com/kcp-dev/virtual-workspace-framework/framework"
	virtualworkspacesdynamic "github.com/kcp-dev/virtual-workspace-framework/pkg/dynamic"
	kcpapidefinition "github.com/kcp-dev/virtual-workspace-framework/pkg/dynamic/apidefinition"
	virtualrootapiserver "github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
)

var Name = "contentconfigurations"

func VirtualWorkspaceBaseURL() string {
	return path.Join("/services", "contentconfigurations")
}

func BuildVirtualWorkspace(
	ctx context.Context,
	cfg config.Config,
	dynamicClient dynamic.ClusterInterface,
	kcpClusterClient kcpclientset.ClusterInterface,
	virtualWorkspaceBaseURL string,
) virtualrootapiserver.NamedVirtualWorkspace {
	clusterResolver := proxy.NewClusterResolver(kcpClusterClient)

	return virtualrootapiserver.NamedVirtualWorkspace{
		Name:     Name,
		Patterns: []string{vwspath.Pattern(virtualWorkspaceBaseURL)},
		VirtualWorkspace: &virtualworkspacesdynamic.DynamicVirtualWorkspace{
			RootPathResolver: vwspath.NewPathResolver(clusterResolver, virtualWorkspaceBaseURL),
			Authorizer: authorization.NewAttributesKeeper(
				authorizer.AuthorizerFunc(func(ctx context.Context, a authorizer.Attributes) (authorizer.Decision, string, error) {
					isAuthenticated := sets.New(a.GetUser().GetGroups()...).Has("system:authenticated")
					if isAuthenticated {
						return authorizer.DecisionAllow, "user is authenticated", nil
					}

					return authorizer.DecisionDeny, "user is not authenticated", nil
				}), // TODO: we can think of a bit more complex authorization logic, e.g. doing some SAR, for now it is better than nothing
			),
			ReadyChecker: framework.ReadyFunc(func() error { return nil }),
			BootstrapAPISetManagement: func(mainConfig genericapiserver.CompletedConfig) (kcpapidefinition.APIDefinitionSetGetter, error) {
				rawResourceSchema, err := dynamicClient.Cluster(logicalcluster.NewPath(cfg.ResourceSchemaWorkspace)).Resource(schema.GroupVersionResource{
					Group:    "apis.kcp.io",
					Version:  "v1alpha1",
					Resource: "apiresourceschemas",
				}).Get(ctx, cfg.ResourceSchemaName, metav1.GetOptions{})
				if err != nil {
					return nil, err
				}

				var resourceSchema kcpapisv1alpha1.APIResourceSchema
				err = runtime.DefaultUnstructuredConverter.FromUnstructured(rawResourceSchema.Object, &resourceSchema)
				if err != nil {
					return nil, err
				}

				providerWSCluster, err := clusterResolver(ctx, logicalcluster.NewPath(cfg.ResourceSchemaWorkspace))
				if err != nil {
					return nil, err
				}

				storageProvider := storage.CreateStorageProviderFunc(
					dynamicClient,
					Lookup(dynamicClient, cfg, providerWSCluster.Name.String()),
				)

				gvr := schema.GroupVersionResource{
					Group:    "ui.platform-mesh.io",
					Version:  "v1alpha1",
					Resource: "contentconfigurations",
				}

				return apidefinition.NewSingleResourceProvider(mainConfig, gvr, &resourceSchema, storageProvider), nil
			},
		},
	}
}
