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

package subroutine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	iclient "go.platform-mesh.io/pm-authentication-operator/internal/client"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// oidcInfoRequeue is how long to wait for an identity provider to publish the
// organization's OIDC information.
const oidcInfoRequeue = 5 * time.Second

// workspaceAuthSubroutine makes kcp authenticate the tokens of an
// organization's issuer in the organization's workspaces.
//
// It is provider-neutral: whatever provisions the identity provider (the
// pm-keycloak-operator per organization, the account-operator for a shared
// issuer) publishes issuer, clients and CA in AccountInfo.spec.oidc, which is
// all that is read here.
type workspaceAuthSubroutine struct {
	mgr             mcmanager.Manager
	kcpClientGetter iclient.KCPClientGetter
	cfg             config.Config
}

func NewWorkspaceAuthConfigurationSubroutine(mgr mcmanager.Manager, kcpClientGetter iclient.KCPClientGetter, cfg config.Config) *workspaceAuthSubroutine {
	return &workspaceAuthSubroutine{
		mgr:             mgr,
		kcpClientGetter: kcpClientGetter,
		cfg:             cfg,
	}
}

var (
	_ subroutines.Initializer = &workspaceAuthSubroutine{}
	_ subroutines.Processor   = &workspaceAuthSubroutine{}
	_ subroutines.Terminator  = &workspaceAuthSubroutine{}
)

func (r *workspaceAuthSubroutine) GetName() string { return "workspaceAuthConfiguration" }

// Initialize implements subroutines.Initializer.
func (r *workspaceAuthSubroutine) Initialize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	return r.reconcile(ctx, obj)
}

// Process implements subroutines.Processor.
func (r *workspaceAuthSubroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	return r.reconcile(ctx, obj)
}

func (r *workspaceAuthSubroutine) reconcile(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	lc := obj.(*kcpcorev1alpha1.LogicalCluster)

	workspaceName := getWorkspaceName(lc)
	if workspaceName == "" {
		return subroutines.OK(), fmt.Errorf("failed to get workspace path")
	}

	cluster, err := r.mgr.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to get cluster from context %w", err)
	}

	var accountInfo pmcorev1alpha1.AccountInfo
	err = cluster.GetClient().Get(ctx, types.NamespacedName{Name: "account"}, &accountInfo)
	if apierrors.IsNotFound(err) {
		return subroutines.StopWithRequeue(oidcInfoRequeue, "waiting for AccountInfo"), nil
	}
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to get AccountInfo: %w", err)
	}

	// Published by the identity provider's operator, possibly after this
	// subroutine first runs.
	oidc := accountInfo.Spec.OIDC
	if oidc == nil || oidc.IssuerURL == "" || len(oidc.Clients) == 0 {
		return subroutines.StopWithRequeue(oidcInfoRequeue, "waiting for OIDC issuer and clients in AccountInfo"), nil
	}

	audiences := make([]string, 0, len(oidc.Clients)+len(r.cfg.AdditionalAudiences))
	for clientName, clientInfo := range oidc.Clients {
		if clientInfo.ClientID == "" {
			return subroutines.OK(), fmt.Errorf("OIDC client %s has empty ClientID in AccountInfo", clientName)
		}
		audiences = append(audiences, clientInfo.ClientID)
	}
	audiences = append(audiences, r.cfg.AdditionalAudiences...)
	// Map order is random; keep the object stable across reconciles.
	slices.Sort(audiences)
	audiences = slices.Compact(audiences)

	jwtAuthenticationConfiguration := kcptenancyv1alpha1.JWTAuthenticator{
		Issuer: kcptenancyv1alpha1.Issuer{
			URL:                  oidc.IssuerURL,
			CertificateAuthority: oidc.CA,
			AudienceMatchPolicy:  kcptenancyv1alpha1.AudienceMatchPolicyMatchAny,
			Audiences:            audiences,
		},
		ClaimMappings: kcptenancyv1alpha1.ClaimMappings{
			Groups: kcptenancyv1alpha1.PrefixedClaimOrExpression{
				Claim:  r.cfg.GroupClaim,
				Prefix: ptr.To(""),
			},
			Username: kcptenancyv1alpha1.PrefixedClaimOrExpression{}, // to be set based on environment
		},
	}

	// If production - default behavior - only verified emails.
	if !r.cfg.DevelopmentAllowUnverifiedEmails {
		jwtAuthenticationConfiguration.ClaimMappings.Username = kcptenancyv1alpha1.PrefixedClaimOrExpression{
			Claim:  r.cfg.UserClaim,
			Prefix: ptr.To(""),
		}
	} else {
		// Development mode - allow both verified and unverified emails.
		jwtAuthenticationConfiguration.ClaimMappings.Username = kcptenancyv1alpha1.PrefixedClaimOrExpression{
			Expression: "claims.email",
		}
		jwtAuthenticationConfiguration.ClaimValidationRules = []kcptenancyv1alpha1.ClaimValidationRule{
			{
				Expression: "claims.?email_verified.orValue(true) == true || claims.?email_verified.orValue(true) == false",
				Message:    "Allowing both verified and unverified emails",
			}}
	}

	orgsClient, err := r.kcpClientGetter.NewClientForLogicalCluster(ctx, config.OrgsClusterPath)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("getting orgs client: %w", err)
	}

	authConfig := &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{ObjectMeta: metav1.ObjectMeta{Name: workspaceName}}
	_, err = controllerutil.CreateOrUpdate(ctx, orgsClient, authConfig, func() error {
		authConfig.Spec = kcptenancyv1alpha1.WorkspaceAuthenticationConfigurationSpec{
			JWT: []kcptenancyv1alpha1.JWTAuthenticator{
				jwtAuthenticationConfiguration,
			},
		}

		return nil
	})
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to create WorkspaceAuthConfiguration resource: %w", err)
	}

	err = r.patchWorkspaceTypes(ctx, orgsClient, workspaceName)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to patch workspace types: %w", err)
	}

	return subroutines.OK(), nil
}

// Terminate deletes the WorkspaceAuthenticationConfiguration created during org init.
func (r *workspaceAuthSubroutine) Terminate(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	lc := obj.(*kcpcorev1alpha1.LogicalCluster)

	workspaceName := getWorkspaceName(lc)
	if workspaceName == "" {
		return subroutines.OK(), fmt.Errorf("failed to get workspace path")
	}

	orgsClient, err := r.kcpClientGetter.NewClientForLogicalCluster(ctx, config.OrgsClusterPath)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("getting orgs client: %w", err)
	}

	_, err = deleteOrgResource(ctx, orgsClient, &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{}, workspaceName)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("deleting WorkspaceAuthenticationConfiguration %s: %w", workspaceName, err)
	}

	return subroutines.OK(), nil
}

func (r *workspaceAuthSubroutine) patchWorkspaceTypes(ctx context.Context, cl ctrlruntimeclient.Client, workspaceName string) error {
	wsTypeList := &kcptenancyv1alpha1.WorkspaceTypeList{}
	if err := cl.List(ctx, wsTypeList, ctrlruntimeclient.MatchingLabels{"core.platform-mesh.io/org": workspaceName}); err != nil {
		return fmt.Errorf("failed to list WorkspaceTypes: %w", err)
	}

	desiredAuthConfig := []kcptenancyv1alpha1.AuthenticationConfigurationReference{
		{Name: workspaceName},
	}

	for _, wsType := range wsTypeList.Items {
		if equality.Semantic.DeepEqual(wsType.Spec.AuthenticationConfigurations, desiredAuthConfig) {
			log.Debug().Msg(fmt.Sprintf("workspaceType %s already has authentication configuration, skip patching", wsType.Name))
			continue
		}

		original := wsType.DeepCopy()
		wsType.Spec.AuthenticationConfigurations = desiredAuthConfig

		if err := cl.Patch(ctx, &wsType, ctrlruntimeclient.MergeFrom(original)); err != nil {
			return fmt.Errorf("failed to patch WorkspaceType %s: %w", wsType.Name, err)
		}
		log.Debug().Msg(fmt.Sprintf("patched workspaceType %s with authentication configuration", wsType.Name))
	}

	return nil
}

// getWorkspaceName returns the name of the organization workspace a
// LogicalCluster belongs to, or "" if its path is not known yet.
func getWorkspaceName(lc *kcpcorev1alpha1.LogicalCluster) string {
	if path, ok := lc.Annotations["kcp.io/path"]; ok {
		pathElements := strings.Split(path, ":")
		return pathElements[len(pathElements)-1]
	}
	return ""
}
