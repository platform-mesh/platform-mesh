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

package predicates

import (
	"fmt"
	"strings"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

const kcpPathAnnotation = "kcp.io/path"

// LogicalClusterIsAccountTypeOrg returns a predicate that filters for
// LogicalClusters belonging to an Account of type "org", i.e. is a child of the
// "root:orgs" cluster.
func LogicalClusterIsAccountTypeOrg() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(object ctrlruntimeclient.Object) bool {
		lc, ok := object.(*kcpcorev1alpha1.LogicalCluster)
		if !ok {
			panic(fmt.Errorf("received non-LogicalCluster resource in LogicalClusterIsAccountTypeOrg predicate"))
		}
		p := lc.Annotations[kcpPathAnnotation]

		parts := strings.Split(p, ":")

		return len(parts) == 3 && parts[0] == "root" && parts[1] == "orgs"
	})
}

// LogicalClusterIsAccount returns a predicate that filters for LogicalClusters
// below an organization in root:orgs: the workspaces of Accounts other than
// organizations. Other workspaces bound to core.platform-mesh.io, such as
// root:orgs itself, are no Accounts.
func LogicalClusterIsAccount() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(object ctrlruntimeclient.Object) bool {
		lc, ok := object.(*kcpcorev1alpha1.LogicalCluster)
		if !ok {
			return false
		}
		parts := strings.Split(lc.Annotations[kcpPathAnnotation], ":")
		return len(parts) > 3 && parts[0] == "root" && parts[1] == "orgs"
	})
}
