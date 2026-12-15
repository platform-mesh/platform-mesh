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

package gateway

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"go.platform-mesh.io/platform-mesh/tests/framework/graphql"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
)

// AccessCluster is the endpoint the gateway serves the access virtual
// workspace at: the ClusterAccess of the access-virtual-workspace chart.
// The portal lists accounts from it when the list view of the content
// configuration sets accessReview.
const AccessCluster = "single-access"

// The mutation the portal sends. The gateway does not create an object
// without a name; a review is not stored, so the name is not used.
const accessReviewMutation = `mutation {
  access_platform_mesh_io {
    v1alpha1 {
      createSelfClusterAccessReview(object: { metadata: { name: "review" } }) {
        status { clusters { clusterName account { name path ready } } }
      }
    }
  }
}`

// AccessibleAccount is an account in the answer of an access review.
type AccessibleAccount struct {
	Name  string
	Path  string
	Ready bool
}

// AccessibleAccounts asks the access virtual workspace, through the gateway
// and as the user with the ID token (tenant.Login), which accounts the user
// can access, the way the portal does for its list of accounts. The review
// is addressed to the workspace at the path workspace of the organization
// org; the answer is the same for every workspace of it. The accounts are
// sorted by path.
func AccessibleAccounts(ctx context.Context, inst pm.Installation, org, workspace, token string) ([]AccessibleAccount, error) {
	var answer struct {
		AccessPlatformMeshIO struct {
			V1alpha1 struct {
				CreateSelfClusterAccessReview *struct {
					Status struct {
						Clusters []struct {
							ClusterName string
							Account     *AccessibleAccount
						}
					}
				}
			}
		} `json:"access_platform_mesh_io"`
	}
	request := graphql.Request{
		Query:      accessReviewMutation,
		Extensions: map[string]any{"clusterTarget": workspace},
	}
	if err := graphql.Send(ctx, inst, org, path(AccessCluster), token, request, &answer); err != nil {
		return nil, fmt.Errorf("access review in %s through the gateway: %w", workspace, err)
	}
	review := answer.AccessPlatformMeshIO.V1alpha1.CreateSelfClusterAccessReview
	if review == nil {
		return nil, fmt.Errorf("access review in %s through the gateway: no review in the answer", workspace)
	}
	accounts := []AccessibleAccount{}
	for _, cluster := range review.Status.Clusters {
		if cluster.Account == nil {
			return nil, fmt.Errorf("access review in %s: cluster %s has no account", workspace, cluster.ClusterName)
		}
		accounts = append(accounts, *cluster.Account)
	}
	slices.SortFunc(accounts, func(a, b AccessibleAccount) int { return strings.Compare(a.Path, b.Path) })
	return accounts, nil
}
