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

	iclient "go.platform-mesh.io/pm-keycloak-operator/internal/client"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// workspaceAuthCleanupSubroutine removes the
// WorkspaceAuthenticationConfiguration of an organization in deletion.
//
// The configuration itself is the pm-authentication-operator's, which also
// removes it for organizations it initialized. Organizations created before
// that operator existed only carry this operator's terminator, so the
// cleanup stays here until those are gone.
type workspaceAuthCleanupSubroutine struct {
	kcpClientGetter iclient.KCPClientGetter
}

func NewWorkspaceAuthCleanupSubroutine(kcpClientGetter iclient.KCPClientGetter) *workspaceAuthCleanupSubroutine {
	return &workspaceAuthCleanupSubroutine{kcpClientGetter: kcpClientGetter}
}

var _ subroutines.Terminator = &workspaceAuthCleanupSubroutine{}

func (r *workspaceAuthCleanupSubroutine) GetName() string { return "workspaceAuthConfigurationCleanup" }

// Terminate deletes the WorkspaceAuthenticationConfiguration of the organization.
func (r *workspaceAuthCleanupSubroutine) Terminate(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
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
