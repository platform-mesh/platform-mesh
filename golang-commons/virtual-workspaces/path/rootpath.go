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

package path

import (
	"context"
	"path"
	"strings"

	"go.platform-mesh.io/golang-commons/virtual-workspaces/authorization"
	"go.platform-mesh.io/golang-commons/virtual-workspaces/proxy"
	"go.platform-mesh.io/golang-commons/virtual-workspaces/storage"

	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/klog/v2"

	"github.com/kcp-dev/kcp/pkg/server/filters"
	"github.com/kcp-dev/logicalcluster/v3"
	"github.com/kcp-dev/virtual-workspace-framework/framework"
)

// ClusterPathWildcard names the http.ServeMux wildcard of Pattern that holds
// the workspace path (or logical cluster name) a request is scoped to. It is
// deliberately not framework.ClusterWildcard: the framework resolves that one
// itself and only accepts logical cluster names, while these virtual workspaces
// are addressed by workspace path, which the clusterResolver turns into a
// logical cluster.
const ClusterPathWildcard = "clusterPath"

// Pattern returns the http.ServeMux pattern of a virtual workspace served
// below virtualWorkspaceBaseURL, e.g. /services/service/clusters/{clusterPath}.
// Pass it as rootapiserver.NamedVirtualWorkspace.Patterns next to the resolver
// NewPathResolver returns for the same base URL.
func Pattern(virtualWorkspaceBaseURL string) string {
	return path.Join(virtualWorkspaceBaseURL, "clusters", "{"+ClusterPathWildcard+"}")
}

// NewPathResolver returns the RootPathResolver of a virtual workspace served
// at Pattern(virtualWorkspaceBaseURL). It resolves the workspace path of the
// request to a logical cluster and puts it into the context.
func NewPathResolver(clusterResolver proxy.ClusterResolver, virtualWorkspaceBaseURL string) framework.RootPathResolverFunc {
	return func(requestContext context.Context, match framework.PathMatch) (accepted bool, prefixToStrip string, completedContext context.Context) {
		// Supported URLs look like this: /services/service/clusters/<cluster>/api…
		klog.V(8).InfoS("handling request in pathResolver", "urlPath", match.Path)

		// Ignore anything that does not target this virtual workspace. The
		// framework only routes requests matching Pattern here, so this
		// guards against being registered under another pattern.
		if !strings.HasPrefix(match.Path, virtualWorkspaceBaseURL+"/") {
			return false, "", requestContext
		}

		// extract cluster name
		segment := match.Value(ClusterPathWildcard)
		if segment == "" {
			return false, "", requestContext
		}
		clusterPath := logicalcluster.NewPath(segment)

		// setup cluster in completed context
		var cluster genericapirequest.Cluster
		if clusterPath == logicalcluster.Wildcard {
			cluster = genericapirequest.Cluster{
				PartialMetadataRequest: filters.IsPartialMetadataRequest(requestContext),
				Wildcard:               true,
			}
		} else {
			var err error
			cluster, err = clusterResolver(requestContext, clusterPath)
			if err != nil {
				return false, "", requestContext
			}
		}

		completedContext = storage.WithClusterPath(requestContext, clusterPath)
		completedContext = genericapirequest.WithCluster(completedContext, cluster)

		// Inject a dummy object into the context which later is filled with real
		// data during the authorization process; this allows two function side-by-side
		// to share data in the same context.
		completedContext = authorization.WithAttributeHolder(completedContext)

		return true, match.PrefixToStrip(), completedContext
	}
}
