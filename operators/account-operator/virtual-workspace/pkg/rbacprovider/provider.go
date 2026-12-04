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

package rbacprovider

import (
	"context"
	"errors"
	"strings"
	"sync"

	"go.platform-mesh.io/account-operator/virtual-workspace/pkg/accessprovider"
	"go.platform-mesh.io/account-operator/virtual-workspace/pkg/graph"

	"k8s.io/client-go/rest"
)

var _ accessprovider.GraphPopulator = (*Provider)(nil)

// Provider is the kcp-native RBAC AccessProvider. It follows an
// APIExportEndpointSlice to the workspaces that bind the access APIExport,
// watches their ClusterRoleBindings and RoleBindings through the virtual
// workspace of the export and projects them onto the access graph, treating
// any binding as "view" — rule-level evaluation against (Cluster)Roles is not
// implemented.
type Provider struct {
	// EndpointBaseURL is the front-proxy URL prefix; a cluster's endpoint is
	// this plus the cluster name.
	EndpointBaseURL string

	// RestConfig reaches the workspace holding the APIExportEndpointSlice.
	RestConfig *rest.Config

	// APIExportEndpointSlice names the slice the provider follows to discover
	// workspaces.
	APIExportEndpointSlice string

	translator *Translator
	engaged    clusterSet
}

// New returns a Provider following the APIExportEndpointSlice named in the
// workspace restConfig points at.
func New(restConfig *rest.Config, apiExportEndpointSlice, endpointBaseURL string) *Provider {
	return &Provider{
		RestConfig:             restConfig,
		APIExportEndpointSlice: apiExportEndpointSlice,
		EndpointBaseURL:        endpointBaseURL,
	}
}

// EngagedClusters returns how many logical clusters the provider is watching.
// Zero on a ready graph means discovery found nothing, which is distinct from
// finding clusters that hold no bindings.
func (p *Provider) EngagedClusters() int {
	return p.engaged.len()
}

type clusterSet struct {
	mu       sync.Mutex
	clusters map[graph.LogicalCluster]struct{}
}

func (s *clusterSet) add(c graph.LogicalCluster) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clusters == nil {
		s.clusters = make(map[graph.LogicalCluster]struct{})
	}
	s.clusters[c] = struct{}{}
}

func (s *clusterSet) remove(c graph.LogicalCluster) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clusters, c)
}

func (s *clusterSet) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.clusters)
}

// Start implements accessprovider.GraphPopulator: it feeds g until ctx is
// done.
func (p *Provider) Start(ctx context.Context, g *graph.Graph) error {
	if p.RestConfig == nil || p.APIExportEndpointSlice == "" {
		return errors.New("rbacprovider needs a client configuration and an APIExportEndpointSlice")
	}
	p.translator = NewTranslator(g)

	return p.runMulticluster(ctx, p.RestConfig, g)
}

func (p *Provider) endpointFor(c graph.LogicalCluster) string {
	base := p.EndpointBaseURL
	if base != "" && !strings.HasSuffix(base, "/") {
		base += "/"
	}

	return base + string(c)
}
