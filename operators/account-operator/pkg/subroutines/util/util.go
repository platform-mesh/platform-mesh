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

package util

import (
	"context"
	"errors"
	"fmt"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

func GetWorkspaceTypeName(accountName string, accountType pmcorev1alpha1.AccountType) string {
	return fmt.Sprintf("%s-%s", accountName, accountType)
}

// FlatWorkspaceTypeName is the name of the WorkspaceType of every workspace
// of the organization created from now on.
func FlatWorkspaceTypeName(orgName string) string {
	return orgName + "-workspace"
}

const OrgsWorkspacePath = "root:orgs"

var ErrOutsideOrgsWorkspace = errors.New("org Account is outside its supported workspace")

// CheckOrgPlacement verifies the canonical path using the engaged workspace's
// reader, which can be scoped by cluster ID before the manager knows its alias.
func CheckOrgPlacement(ctx context.Context, reader ctrlruntimeclient.Reader) error {
	logicalCluster := &kcpcorev1alpha1.LogicalCluster{}
	if err := reader.Get(ctx, ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, logicalCluster); err != nil {
		return fmt.Errorf("read LogicalCluster to verify org Account placement: %w", err)
	}
	path := logicalCluster.Annotations[kcpcore.LogicalClusterPathAnnotationKey]
	if path == "" {
		return fmt.Errorf("cannot verify org Account placement: LogicalCluster is missing the %s annotation", kcpcore.LogicalClusterPathAnnotationKey)
	}
	if path != OrgsWorkspacePath {
		return fmt.Errorf("%w: expected %q, got %q", ErrOutsideOrgsWorkspace, OrgsWorkspacePath, path)
	}
	return nil
}
