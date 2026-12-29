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

package tuples

import (
	"fmt"
	"strings"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/fga/util"
	"go.platform-mesh.io/iam-service/pkg/graph"
)

func GenerateContextualTuples(rctx *graph.ResourceContext, ai *pmcorev1alpha1.AccountInfo) *openfgav1.ContextualTupleKeys {
	tuples := &openfgav1.ContextualTupleKeys{}

	accFGATypeName := util.ConvertToTypeName("core.platform-mesh.io", "Account")
	accObject := fmt.Sprintf("%s:%s/%s", accFGATypeName, ai.Spec.Account.OriginClusterId, ai.Spec.Account.Name)

	namespace := resourceNamespace(rctx.Resource)
	var nsObject string
	if namespace != "" {
		nsFGATypeName := util.ConvertToTypeName("", "Namespace")
		nsObject = fmt.Sprintf("%s:%s/%s", nsFGATypeName, ai.Spec.Account.GeneratedClusterId, namespace)

		// Add namespace contextual tuple
		namespaceTuple := &openfgav1.TupleKey{
			Object:   nsObject,
			Relation: "parent",
			User:     accObject,
		}
		tuples.TupleKeys = append(tuples.TupleKeys, namespaceTuple)
	}

	if !managedTuple(rctx.Group, rctx.Kind) {
		resFGATypeName := util.ConvertToTypeName(rctx.Group, rctx.Kind)
		resTuple := &openfgav1.TupleKey{
			Object:   ResourceObject(resFGATypeName, ai.Spec.Account.GeneratedClusterId, rctx.Resource),
			Relation: "parent",
		}
		if namespace != "" {
			resTuple.User = nsObject
		} else {
			resTuple.User = accObject
		}
		tuples.TupleKeys = append(tuples.TupleKeys, resTuple)
	}

	return tuples
}

// ResourceObject returns <type>:<cluster>/[<namespace>/]<encoded name>; a nil or empty namespace is omitted.
func ResourceObject(fgaTypeName, clusterId string, res *graph.Resource) string {
	name := util.EncodeName(res.Name)
	if namespace := resourceNamespace(res); namespace != "" {
		return fmt.Sprintf("%s:%s/%s/%s", fgaTypeName, clusterId, namespace, name)
	}
	return fmt.Sprintf("%s:%s/%s", fgaTypeName, clusterId, name)
}

func resourceNamespace(res *graph.Resource) string {
	if res.Namespace == nil {
		return ""
	}
	return *res.Namespace
}

func managedTuple(group, kind string) bool {
	switch strings.ToLower(group) {
	case "core.platform-mesh.io":
		switch strings.ToLower(kind) {
		case "account":
			return true
		}
	}
	return false
}
