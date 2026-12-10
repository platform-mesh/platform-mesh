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
	"strings"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/pm-authentication-operator/internal/authconfig"
	iclient "go.platform-mesh.io/pm-authentication-operator/internal/client"
	"go.platform-mesh.io/pm-authentication-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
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
	// A new workspace has no AccountInfo yet, and until its binding of the
	// core export is ready not even the kind.
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return subroutines.StopWithRequeue(oidcInfoRequeue, "waiting for AccountInfo"), nil
	}
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to get AccountInfo: %w", err)
	}

	// Published by the identity provider's operator, possibly after this
	// subroutine first runs.
	oidc := accountInfo.Spec.OIDC
	if !authconfig.Ready(oidc) {
		return subroutines.StopWithRequeue(oidcInfoRequeue, "waiting for OIDC issuer and clients in AccountInfo"), nil
	}

	orgsClient, err := r.kcpClientGetter.NewClientForLogicalCluster(ctx, config.OrgsClusterPath)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("getting orgs client: %w", err)
	}

	if err := authconfig.Ensure(ctx, orgsClient, r.cfg, workspaceName, oidc); err != nil {
		return subroutines.OK(), err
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

// getWorkspaceName returns the name of the organization workspace a
// LogicalCluster belongs to, or "" if its path is not known yet.
func getWorkspaceName(lc *kcpcorev1alpha1.LogicalCluster) string {
	if path, ok := lc.Annotations["kcp.io/path"]; ok {
		pathElements := strings.Split(path, ":")
		return pathElements[len(pathElements)-1]
	}
	return ""
}
