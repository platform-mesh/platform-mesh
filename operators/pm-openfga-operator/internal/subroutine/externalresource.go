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

	openfgav1 "github.com/openfga/api/proto/openfga/v1"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	fgautil "go.platform-mesh.io/golang-commons/fga/util"
	"go.platform-mesh.io/golang-commons/logger"
	iclient "go.platform-mesh.io/pm-openfga-operator/internal/client"
	"go.platform-mesh.io/pm-openfga-operator/internal/fga"
	platformmeshpath "go.platform-mesh.io/pm-openfga-operator/internal/platformmesh"
	"go.platform-mesh.io/subroutines"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kcp-dev/logicalcluster/v3"
)

// ExternalResourceSubroutine prepares and performs resource-local grant cleanup.
type ExternalResourceSubroutine struct {
	fga     openfgav1.OpenFGAServiceClient
	clients iclient.KCPClientGetter
	stores  fga.StoreIDGetter
}

func NewExternalResourceSubroutine(fgaClient openfgav1.OpenFGAServiceClient, clients iclient.KCPClientGetter, stores fga.StoreIDGetter) *ExternalResourceSubroutine {
	return &ExternalResourceSubroutine{fga: fgaClient, clients: clients, stores: stores}
}

func (s *ExternalResourceSubroutine) GetName() string { return "ExternalResourceTuples" }

func (s *ExternalResourceSubroutine) Finalizers(_ ctrlruntimeclient.Object) []string {
	return []string{"openfga.platform-mesh.io/external-resource"}
}

func (s *ExternalResourceSubroutine) storeID(ctx context.Context, resource *pmopenfgav1alpha1.ExternalResource) (string, error) {
	client, err := s.clients.NewClientForLogicalCluster(ctx, logicalcluster.From(resource).String())
	if err != nil {
		return "", fmt.Errorf("getting external resource workspace: %w", err)
	}
	var info pmcorev1alpha1.AccountInfo
	if err := client.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
		return "", fmt.Errorf("getting external resource account info: %w", err)
	}
	accountPath, err := platformmeshpath.NewAccountPath(info.Spec.Account.Path)
	if err != nil {
		return "", fmt.Errorf("getting external resource account path: %w", err)
	}
	storeID, err := s.stores.Get(ctx, accountPath.Org().Base())
	if err != nil {
		return "", fmt.Errorf("getting external resource store: %w", err)
	}
	return storeID, nil
}

func externalResourceObject(resource *pmopenfgav1alpha1.ExternalResource) string {
	return fmt.Sprintf("%s:%s/%s", fgautil.ConvertToTypeName(resource.Spec.ResourceType.Group, resource.Spec.ResourceType.Kind), logicalcluster.From(resource), resource.Name)
}

func (s *ExternalResourceSubroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	resource := obj.(*pmopenfgav1alpha1.ExternalResource)
	if resource.Status.StoreID != "" {
		return subroutines.OK(), nil
	}
	storeID, err := s.storeID(ctx, resource)
	if err != nil {
		return subroutines.OK(), err
	}
	resource.Status.StoreID = storeID
	return subroutines.OK(), nil
}

func (s *ExternalResourceSubroutine) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	resource := obj.(*pmopenfgav1alpha1.ExternalResource)
	storeID := resource.Status.StoreID
	if storeID == "" {
		return subroutines.OK(), nil
	}
	tm := fga.NewTupleManager(s.fga, storeID, fga.AuthorizationModelIDLatest, logger.LoadLoggerFromContext(ctx))
	tuples, err := tm.ListWithKey(ctx, &openfgav1.ReadRequestTupleKey{Object: externalResourceObject(resource)})
	if err != nil {
		if fga.IsStoreNotFound(err) {
			return subroutines.OK(), nil
		}
		return subroutines.OK(), fmt.Errorf("listing external resource tuples: %w", err)
	}
	// IAM writes assignees before the role-to-resource edge. Include both standard
	// role objects even when that edge was never written successfully.
	rolePrefix := fmt.Sprintf("role:%s/%s/%s/", fgautil.ConvertToTypeName(resource.Spec.ResourceType.Group, resource.Spec.ResourceType.Kind), logicalcluster.From(resource), resource.Name)
	roles := map[string]struct{}{rolePrefix + "owner": {}, rolePrefix + "member": {}}
	for _, tuple := range tuples {
		if strings.HasPrefix(tuple.User, rolePrefix) {
			roles[strings.TrimSuffix(tuple.User, "#assignee")] = struct{}{}
		}
	}
	for role := range roles {
		assignees, err := tm.ListWithKey(ctx, &openfgav1.ReadRequestTupleKey{Object: role})
		if err != nil {
			if fga.IsStoreNotFound(err) {
				return subroutines.OK(), nil
			}
			return subroutines.OK(), fmt.Errorf("listing external resource role assignees: %w", err)
		}
		tuples = append(tuples, assignees...)
	}
	if err := tm.DeleteChunked(ctx, tuples); err != nil {
		if fga.IsStoreNotFound(err) {
			return subroutines.OK(), nil
		}
		return subroutines.OK(), fmt.Errorf("deleting external resource grants: %w", err)
	}
	return subroutines.OK(), nil
}

var (
	_ subroutines.Processor = &ExternalResourceSubroutine{}
	_ subroutines.Finalizer = &ExternalResourceSubroutine{}
)
