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

package contextual

import (
	"context"
	"fmt"
	"strings"
	"time"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	"go.platform-mesh.io/pm-openfga-authz-webhook/pkg/authorization"
	"go.platform-mesh.io/pm-openfga-authz-webhook/pkg/clustercache"
	"go.platform-mesh.io/pm-openfga-authz-webhook/pkg/retry"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

const (
	maxRelationLength   = 50
	systemClusterPrefix = "system:cluster:"
	bindVerb            = "bind"
)

type contextualAuthorizer struct {
	clusterKey          string
	fga                 openfgav1.OpenFGAServiceClient
	clusterCache        clustercache.Provider
	resourceClusters    clustercache.ClusterGetter
	cacheMissTracker    retry.Tracker[string]
	cacheMissRetryAfter time.Duration
}

var _ authorization.Handler = &contextualAuthorizer{}

func New(fga openfgav1.OpenFGAServiceClient, clusterCache clustercache.Provider, clusterKey string, cacheMissTracker retry.Tracker[string], cacheMissRetryAfter time.Duration, resourceClusters clustercache.ClusterGetter) authorization.Handler {
	return &contextualAuthorizer{
		fga:                 fga,
		clusterKey:          clusterKey,
		clusterCache:        clusterCache,
		resourceClusters:    resourceClusters,
		cacheMissTracker:    cacheMissTracker,
		cacheMissRetryAfter: cacheMissRetryAfter,
	}
}

func (c *contextualAuthorizer) Handle(ctx context.Context, req authorization.Request) authorization.Response {
	klog.V(5).Info("handling request in ContextualAuthorizer")

	if req.Spec.Extra == nil {
		klog.V(5).Info("request does not contain Extra attributes, skipping")
		return authorization.NoOpinion()
	}

	attrs := req.Spec.ResourceAttributes

	cn, ok := req.Spec.Extra[c.clusterKey]
	if !ok || len(cn) == 0 {
		klog.V(5).Infof("request does not contain expected Extra attribute %q, skipping", c.clusterKey)
		return authorization.NoOpinion()
	}

	clusterName := cn[0]

	klog.V(5).InfoS("found cluster name", "clusterName", clusterName)

	if req.Spec.ResourceAttributes == nil {
		klog.V(5).Info("request does not contain ResourceAttributes, skipping")
		return authorization.NoOpinion()
	}

	// Handle bind verb for kcp separately
	// it requires consumer and provider cluster info
	if attrs.Verb == bindVerb && attrs.Group == "apis.kcp.io" {
		return c.handleKCPBindCheck(ctx, req)
	}

	clusterInfo, ok := c.clusterCache.Get(multicluster.ClusterName(clusterName))
	if !ok {
		if c.cacheMissTracker.ShouldRetry(clusterName) {
			klog.V(5).InfoS("cluster not found in cache, retrying", "clusterName", clusterName)
			c.cacheMissTracker.Retried(clusterName)
			return authorization.Retry(c.cacheMissRetryAfter)
		}

		klog.V(5).InfoS("cluster not found in cache", "clusterName", clusterName)
		return authorization.NoOpinion()
	}

	klog.V(5).InfoS("found cluster info in cache",
		"clusterName", clusterName,
		"storeID", clusterInfo.StoreID,
		"accountName", clusterInfo.AccountName,
		"parentClusterID", clusterInfo.ParentClusterID)

	checkInput, err := BuildResourceCheckInput(ctx, attrs, req.Spec.User, clusterName, clusterInfo, c.resourceClusters)
	if err != nil {
		klog.ErrorS(err, "failed to build check input")
		return authorization.NoOpinion()
	}

	klog.InfoS("calling fga", "object", checkInput.Object, "relation", checkInput.Relation)

	check := &openfgav1.CheckRequest{
		StoreId: checkInput.StoreID,
		TupleKey: &openfgav1.CheckRequestTupleKey{
			Object:   checkInput.Object,
			Relation: checkInput.Relation,
			User:     checkInput.User,
		},
	}

	if checkInput.ContextualTuples != nil {
		check.ContextualTuples = &openfgav1.ContextualTupleKeys{
			TupleKeys: checkInput.ContextualTuples,
		}
	}

	response, err := c.fga.Check(ctx, check)
	if err != nil {
		klog.ErrorS(err, "failed to perform OpenFGA check")
		return authorization.NoOpinion()
	}

	klog.V(5).InfoS("performed OpenFGA check", "allowed", response.Allowed)

	if response.Allowed {
		return authorization.Allowed()
	}

	return authorization.NoOpinion()
}

func (c *contextualAuthorizer) handleKCPBindCheck(ctx context.Context, req authorization.Request) authorization.Response {
	attrs := req.Spec.ResourceAttributes
	if attrs == nil {
		klog.V(5).Info("bind request does not contain ResourceAttributes, skipping")
		return authorization.NoOpinion()
	}

	providerCluster, ok := req.Spec.Extra[c.clusterKey]
	if !ok || len(providerCluster) == 0 {
		klog.V(5).InfoS("bind request missing provider cluster in Extra", "clusterKey", c.clusterKey)
		return authorization.NoOpinion()
	}
	providerClusterName := providerCluster[0]

	consumerClusterID := ""
	for _, group := range req.Spec.Groups {
		if id, ok := strings.CutPrefix(group, systemClusterPrefix); ok {
			consumerClusterID = id
			break
		}
	}

	if consumerClusterID == "" {
		klog.V(5).InfoS("bind request missing consumer cluster in Groups")
		return authorization.NoOpinion()
	}

	consumerInfo, ok := c.clusterCache.Get(multicluster.ClusterName(consumerClusterID))
	if !ok {
		if c.cacheMissTracker.ShouldRetry(consumerClusterID) {
			klog.V(5).InfoS("consumer cluster not found in cache, retrying", "clusterID", consumerClusterID)
			c.cacheMissTracker.Retried(consumerClusterID)
			return authorization.Retry(c.cacheMissRetryAfter)
		}
		klog.V(5).InfoS("consumer cluster not found in cache", "clusterID", consumerClusterID)
		return authorization.NoOpinion()
	}

	klog.V(5).InfoS("fetched consumer cluster info from cache",
		"consumerAccount", consumerInfo.AccountName,
		"consumerParentClusterID", consumerInfo.ParentClusterID,
		"storeID", consumerInfo.StoreID)

	gvr := schema.GroupVersionResource{
		Group:    attrs.Group,
		Resource: attrs.Resource,
	}

	// The lazy RESTMapper only knows a group after a lookup like KindFor; before it the singular is empty.
	if _, err := consumerInfo.RESTMapper.KindFor(gvr); err != nil {
		klog.ErrorS(err, "failed to get kind for resource", "resource", gvr)
		return authorization.NoOpinion()
	}

	singular, err := consumerInfo.RESTMapper.ResourceSingularizer(attrs.Resource)
	if err != nil || singular == "" {
		klog.ErrorS(err, "failed to singularize resource", "resource", attrs.Resource)
		return authorization.NoOpinion()
	}

	_, resourceObjectType := BuildObjectType(gvr, singular)

	resourceToBind := renderObject(resourceObjectType, providerClusterName, "", attrs.Name)
	consumerAccountObject := fmt.Sprintf("core_platform-mesh_io_account:%s/%s",
		consumerInfo.ParentClusterID,
		consumerInfo.AccountName)

	check := &openfgav1.CheckRequest{
		StoreId: consumerInfo.StoreID,
		TupleKey: &openfgav1.CheckRequestTupleKey{
			Object:   consumerAccountObject,
			Relation: bindVerb,
			User:     resourceToBind,
		},
	}
	klog.InfoS("calling fga", "object", consumerAccountObject, "relation", attrs.Verb)

	response, err := c.fga.Check(ctx, check)
	if err != nil {
		klog.ErrorS(err, "failed to perform OpenFGA check for bind")
		return authorization.NoOpinion()
	}

	klog.InfoS("performed OpenFGA bind check", "allowed", response.Allowed)

	if response.Allowed {
		return authorization.Allowed()
	}

	return authorization.NoOpinion()
}
