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

package directive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/gqlerror"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmcontext "go.platform-mesh.io/golang-commons/context"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/accountinfo"
	appcontext "go.platform-mesh.io/iam-service/pkg/context"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/metrics"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8smeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	authorizationv1client "k8s.io/client-go/kubernetes/typed/authorization/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// selfSubjectAccessReviewer issues a SelfSubjectAccessReview against a kcp
// workspace using the end user's identity. It is abstracted so tests can inject
// a fake without a live apiserver.
type selfSubjectAccessReviewer func(ctx context.Context, workspacePath, authHeader string, attrs *authorizationv1.ResourceAttributes) (bool, error)

type AuthorizedDirective struct {
	air        accountinfo.Retriever
	wcClient   workspace.ClientFactory
	coreClient workspace.ClientFactory
	restCfg    *rest.Config
	ssar       selfSubjectAccessReviewer
	log        *logger.Logger
}

// NewAuthorizedDirective creates the directive that authorizes GraphQL fields by
// issuing a native SelfSubjectAccessReview (SSAR) against the user's workspace.
// The check flows kcp -> pm-openfga-authz-webhook -> OpenFGA, so OpenFGA stays an
// implementation detail rather than a direct dependency of iam-service.
func NewAuthorizedDirective(air accountinfo.Retriever, cf, coreClient workspace.ClientFactory, restCfg *rest.Config, log *logger.Logger) *AuthorizedDirective {
	d := &AuthorizedDirective{
		air: air, wcClient: cf, coreClient: coreClient, restCfg: restCfg, log: log,
	}
	d.ssar = newRESTSelfSubjectAccessReviewer(restCfg, log)
	return d
}

// NewAuthorizedDirectiveWithReviewer creates a directive with a custom SSAR
// implementation. Intended for testing with a fake reviewer.
func NewAuthorizedDirectiveWithReviewer(air accountinfo.Retriever, cf workspace.ClientFactory, ssar selfSubjectAccessReviewer, log *logger.Logger) *AuthorizedDirective {
	return &AuthorizedDirective{
		air: air, wcClient: cf, coreClient: cf, ssar: ssar, log: log,
	}
}

func (a AuthorizedDirective) Authorized(ctx context.Context, _ any, next graphql.Resolver, permission string) (any, error) {
	a.log.Debug().Msg("Authorized directive called with permission: " + permission)

	if _, err := pmcontext.GetWebTokenFromContext(ctx); err != nil {
		return nil, errors.Wrap(err, "failed to get web token from context")
	}

	authHeader, err := pmcontext.GetAuthHeaderFromContext(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get auth header from context")
	}

	kctx, err := appcontext.GetKCPContext(ctx)
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get kcp user context")
	}
	a.log.Debug().Str("context", fmt.Sprintf("%+v", kctx)).Msg("Retrieved kcp context")

	fieldCtx := graphql.GetFieldContext(ctx)
	rctx, err := extractResourceContextFromArguments(fieldCtx.Args)
	if err != nil { // coverage-ignore
		return nil, err
	}
	if rctx == nil {
		return nil, gqlerror.Errorf("resource context is nil")
	}
	a.log.Debug().
		Str("group", rctx.Group).
		Str("kind", rctx.Kind).
		Str("Resource", fmt.Sprintf("%+v", rctx.Resource)).
		Msg("Retrieved resource context")

	// Retrieve account info from kcp workspace
	path := rctx.AccountPath
	if rctx.Group == "core.platform-mesh.io" && rctx.Kind == "Account" {
		path = fmt.Sprintf("%s:%s", path, rctx.Resource.Name)
	}
	ai, err := a.air.Get(ctx, multicluster.ClusterName(path))
	if err != nil { // coverage-ignore
		return nil, errors.Wrap(err, "failed to get account info from kcp context")
	}

	if ai.Spec.Organization.Name != kctx.OrganizationName {
		return nil, gqlerror.Errorf("unauthorized")
	}

	// AccountInfo describes the account's workspace. The Account resource
	// itself lives in the origin cluster.
	clusterId := ai.Spec.Account.GeneratedClusterId
	if rctx.Group == "core.platform-mesh.io" && rctx.Kind == "Account" {
		clusterId = ai.Spec.Account.OriginClusterId
	}

	var mapper k8smeta.RESTMapper
	if isNamespace(rctx) {
		// The namespace is a builtin resource. Look it up using the caller
		// instead of the service's scoped APIExport credentials.
		exists, err := a.namespaceExists(ctx, rctx, authHeader)
		if err != nil {
			return nil, errors.Wrap(err, "failed to check namespace existence")
		}
		if !exists {
			return nil, gqlerror.Errorf("resource does not exist")
		}
	} else {
		factory, target := a.wcClient, rctx.AccountPath
		if rctx.Group == pmcorev1alpha1.GroupName {
			factory, target = a.coreClient, clusterId
		}
		wsClient, err := factory.New(ctx, multicluster.ClusterName(target))
		if err != nil {
			return nil, errors.Wrap(err, "failed to get workspace client")
		}
		exists, err := a.testIfResourceExists(ctx, rctx, wsClient)
		if err != nil {
			return nil, errors.Wrap(err, "failed to test if resource exists")
		}
		if !exists {
			return nil, gqlerror.Errorf("resource does not exist")
		}
		mapper = wsClient.RESTMapper()
	}

	allowed, err := a.testIfAllowed(ctx, rctx, permission, path, authHeader, mapper)
	if err != nil {
		return nil, errors.Wrap(err, "failed to test if action is allowed")
	}
	if !allowed {
		return nil, gqlerror.Errorf("unauthorized")
	}

	return next(ctx)
}

// testIfAllowed issues a SelfSubjectAccessReview to the given workspace using the
// caller's identity (authHeader), with the permission carried verbatim as the
// SAR verb. The webhook resolves the same OpenFGA relation as the permission
// string, matching the previous direct-Check semantics.
func (a AuthorizedDirective) testIfAllowed(ctx context.Context, rctx *graph.ResourceContext, permission, workspacePath, authHeader string, mapper k8smeta.RESTMapper) (bool, error) {
	start := time.Now()
	defer func() {
		metrics.AuthorizationDuration.WithLabelValues(permission).Observe(time.Since(start).Seconds())
	}()

	attrs, err := resourceAttributes(rctx, permission, mapper)
	if err != nil {
		metrics.AuthorizationChecks.WithLabelValues("error").Inc()
		return false, err
	}

	review := func(attrs *authorizationv1.ResourceAttributes) (bool, error) {
		allowed, err := a.ssar(ctx, workspacePath, authHeader, attrs)
		// Without any role in the workspace the caller may not even ask.
		if apierrors.IsForbidden(err) {
			return false, nil
		}
		return allowed, err
	}

	allowed, err := review(attrs)
	if err != nil {
		metrics.AuthorizationChecks.WithLabelValues("error").Inc()
		return false, errors.Wrap(err, "failed to perform self subject access review")
	}

	if !allowed && isNamespace(rctx) {
		// Native RBAC can grant these custom verbs on the namespaced
		// RoleBinding resource. The existing Namespace review covers OpenFGA.
		allowed, err = review(&authorizationv1.ResourceAttributes{
			Verb: permission, Group: rbacv1.GroupName, Version: "v1", Resource: "rolebindings", Namespace: rctx.Resource.Name,
		})
		if err != nil {
			metrics.AuthorizationChecks.WithLabelValues("error").Inc()
			return false, errors.Wrap(err, "failed to review namespace role binding permissions")
		}
	}

	if allowed {
		metrics.AuthorizationChecks.WithLabelValues("allowed").Inc()
	} else {
		metrics.AuthorizationChecks.WithLabelValues("denied").Inc()
	}

	return allowed, nil
}

func isNamespace(rctx *graph.ResourceContext) bool {
	return rctx.Group == "" && rctx.Kind == "Namespace" &&
		rctx.Resource != nil && rctx.Resource.Name != "" && rctx.Resource.Namespace == nil
}

func (a AuthorizedDirective) namespaceExists(ctx context.Context, rctx *graph.ResourceContext, authHeader string) (bool, error) {
	cfg, err := workspaceConfig(a.restCfg, rctx.AccountPath, authHeader)
	if err != nil {
		return false, err
	}
	client, err := coreclient.NewForConfig(cfg)
	if err != nil {
		return false, err
	}
	_, err = client.Namespaces().Get(ctx, rctx.Resource.Name, metav1.GetOptions{})
	// A namespaced binding can authorize managing its namespace's roles
	// independently of the cluster-scoped namespace object. The subsequent
	// access review still has to authorize the requested permission.
	if apierrors.IsForbidden(err) {
		return true, nil
	}
	return err == nil, ctrlruntimeclient.IgnoreNotFound(err)
}

// resourceAttributes maps a GraphQL ResourceContext to SAR ResourceAttributes.
func resourceAttributes(rctx *graph.ResourceContext, permission string, mapper k8smeta.RESTMapper) (*authorizationv1.ResourceAttributes, error) {
	if isNamespace(rctx) {
		return &authorizationv1.ResourceAttributes{Verb: permission, Version: "v1", Resource: "namespaces", Name: rctx.Resource.Name}, nil
	}
	mapping, err := mapper.RESTMapping(schema.GroupKind{Group: rctx.Group, Kind: rctx.Kind})
	if err != nil {
		return nil, errors.Wrap(err, "failed to resolve REST mapping for %s/%s", rctx.Group, rctx.Kind)
	}

	attrs := &authorizationv1.ResourceAttributes{
		Verb:     permission,
		Group:    mapping.Resource.Group,
		Version:  mapping.Resource.Version,
		Resource: mapping.Resource.Resource,
		Name:     rctx.Resource.Name,
	}
	if rctx.Resource.Namespace != nil {
		attrs.Namespace = *rctx.Resource.Namespace
	}

	return attrs, nil
}

// newRESTSelfSubjectAccessReviewer returns a reviewer that POSTs a
// SelfSubjectAccessReview to the given kcp workspace using the caller's
// Authorization header. The apiserver fills in the user identity (and the
// cluster-name Extra the webhook relies on); iam-service never impersonates.
func newRESTSelfSubjectAccessReviewer(baseCfg *rest.Config, log *logger.Logger) selfSubjectAccessReviewer {
	return func(ctx context.Context, workspacePath, authHeader string, attrs *authorizationv1.ResourceAttributes) (bool, error) {
		cfg, err := workspaceConfig(baseCfg, workspacePath, authHeader)
		if err != nil {
			return false, err
		}

		client, err := authorizationv1client.NewForConfig(cfg)
		if err != nil {
			return false, errors.Wrap(err, "failed to create authorization client")
		}

		review := &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: attrs,
			},
		}

		res, err := client.SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
		if err != nil {
			return false, err
		}

		if res.Status.EvaluationError != "" {
			log.Debug().
				Str("evaluationError", res.Status.EvaluationError).
				Bool("allowed", res.Status.Allowed).
				Msg("SelfSubjectAccessReview returned an evaluation error")
		}

		return res.Status.Allowed, nil
	}
}

// workspaceConfig derives a per-request rest.Config pointing at the kcp
// workspace path and carrying the caller's Authorization header verbatim. Any
// service-account credentials from the base config are stripped so the request
// is authenticated solely as the end user.
func workspaceConfig(baseCfg *rest.Config, workspacePath, authHeader string) (*rest.Config, error) {
	if baseCfg == nil {
		return nil, errors.New("nil rest config")
	}

	cfg := rest.CopyConfig(baseCfg)
	cfg.BearerToken = ""
	cfg.BearerTokenFile = ""
	cfg.CertData = nil
	cfg.CertFile = ""
	cfg.KeyData = nil
	cfg.KeyFile = ""
	cfg.Username = ""
	cfg.Password = ""
	cfg.Impersonate = rest.ImpersonationConfig{}
	cfg.AuthProvider = nil
	cfg.AuthConfigPersister = nil
	cfg.ExecProvider = nil

	host, err := url.Parse(cfg.Host)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse host from rest config")
	}
	cfg.Host = fmt.Sprintf("%s://%s/clusters/%s", host.Scheme, host.Host, workspacePath)

	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &authHeaderRoundTripper{header: authHeader, next: rt}
	})

	return cfg, nil
}

// authHeaderRoundTripper injects the caller's Authorization header on every
// request so the workspace apiserver authenticates as the end user.
type authHeaderRoundTripper struct {
	header string
	next   http.RoundTripper
}

func (t *authHeaderRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", t.header)
	return t.next.RoundTrip(req)
}

func (a AuthorizedDirective) testIfResourceExists(ctx context.Context, rctx *graph.ResourceContext, wsClient ctrlruntimeclient.Client) (bool, error) {
	mapping, err := wsClient.RESTMapper().RESTMapping(schema.GroupKind{Group: rctx.Group, Kind: rctx.Kind})
	if err != nil {
		return false, errors.Wrap(err, "failed to resolve resource kind")
	}
	resource := &unstructured.Unstructured{}
	resource.SetGroupVersionKind(mapping.GroupVersionKind)

	// Try to get the resource
	clObj := ctrlruntimeclient.ObjectKey{Name: rctx.Resource.Name}
	if rctx.Resource.Namespace != nil {
		clObj.Namespace = *rctx.Resource.Namespace
	}
	err = wsClient.Get(ctx, clObj, resource)
	return err == nil, ctrlruntimeclient.IgnoreNotFound(err)
}

const resourceContextParamName = "context"

func extractResourceContextFromArguments(args map[string]any) (*graph.ResourceContext, error) {
	o, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}

	var normalizedArgs map[string]any
	err = json.Unmarshal(o, &normalizedArgs)
	if err != nil { // coverage-ignore
		return nil, err
	}
	val, ok := normalizedArgs[resourceContextParamName]
	if !ok {
		return nil, fmt.Errorf("unable to extract param from request for given paramName %q", resourceContextParamName)
	}
	valBytes, err := json.Marshal(val)
	if err != nil { // coverage-ignore
		return nil, fmt.Errorf("failed to marshal param value: %w", err)
	}
	var paramValue graph.ResourceContext
	err = json.Unmarshal(valBytes, &paramValue)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal param to ResourceContext: %w", err)
	}
	return &paramValue, nil
}
