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
	"os"
	"slices"
	"strings"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	iclient "go.platform-mesh.io/pm-openfga-operator/internal/client"
	"go.platform-mesh.io/pm-openfga-operator/internal/fga"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// NewWorkspaceInitializer reads the core module from cfg.CoreModulePath.
func NewWorkspaceInitializer(cfg config.Config, mgr mcmanager.Manager, kcpClientGetter iclient.KCPClientGetter, creatorRelation, objectType string, kcpHelper iclient.KCPClientGetter) (*workspaceInitializer, error) {
	res, err := os.ReadFile(cfg.CoreModulePath)
	if err != nil {
		return nil, fmt.Errorf("reading core module: %w", err)
	}

	return &workspaceInitializer{
		kcpClientGetter: kcpClientGetter,
		coreModule:      string(res),
		initializerName: cfg.InitializerName(),
		mgr:             mgr,
		cfg:             cfg,
		creatorRelation: creatorRelation,
		objectType:      objectType,
	}, nil
}

var (
	_ subroutines.Initializer = &workspaceInitializer{}
	_ subroutines.Processor   = &workspaceInitializer{}
	_ subroutines.Terminator  = &workspaceInitializer{}
)

type workspaceInitializer struct {
	mgr             mcmanager.Manager
	kcpClientGetter iclient.KCPClientGetter
	cfg             config.Config
	coreModule      string
	initializerName string

	objectType      string
	creatorRelation string
}

func (w *workspaceInitializer) GetName() string { return "WorkspaceInitializer" }

// Initialize implements subroutines.Initializer.
func (w *workspaceInitializer) Initialize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	return w.reconcile(ctx, obj)
}

// Process implements subroutines.Processor.
func (w *workspaceInitializer) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	return w.reconcile(ctx, obj)
}

func (w *workspaceInitializer) reconcile(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	lc := obj.(*kcpcorev1alpha1.LogicalCluster)

	cluster, err := w.mgr.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to get cluster from context: %w", err)
	}

	var ai pmcorev1alpha1.AccountInfo
	if err := cluster.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &ai); err != nil {
		// IsNoMatch means the API isn't available yet
		// IsNotFound means the AccountInfo hasn't been created yet
		if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return subroutines.StopWithRequeue(5*time.Second, "AccountInfo not available yet, requeuing"), nil
		}
		return subroutines.OK(), fmt.Errorf("getting AccountInfo for LogicalCluster: %w", err)
	}

	orgsClient, err := w.kcpClientGetter.NewClientForLogicalCluster(ctx, "root:orgs")
	if err != nil {
		return subroutines.OK(), fmt.Errorf("getting orgs client: %w", err)
	}
	var acc pmcorev1alpha1.Account
	if err := orgsClient.Get(ctx, ctrlruntimeclient.ObjectKey{
		Name: ai.Spec.Account.Name,
	}, &acc); err != nil {
		return subroutines.OK(), fmt.Errorf("getting Account in platform-mesh-system: %w", err)
	}

	store := pmopenfgav1alpha1.Store{
		ObjectMeta: metav1.ObjectMeta{Name: generateStoreName(lc)},
	}

	if acc.Spec.Creator == nil || *acc.Spec.Creator == "" {
		return subroutines.OK(), fmt.Errorf("account creator is nil or empty")
	}
	tuples, err := fga.TuplesForOrganization(fga.TuplesForOrganizationInput{
		BaseTuplesInput: fga.BaseTuplesInput{
			Creator:                *acc.Spec.Creator,
			AccountOriginClusterID: ai.Spec.Account.OriginClusterId,
			AccountName:            ai.Spec.Account.Name,
			CreatorRelation:        w.creatorRelation,
			ObjectType:             w.objectType,
		},
	})
	if err != nil {
		return subroutines.OK(), fmt.Errorf("building tuples for organization: %w", err)
	}
	if w.cfg.CreatorTuplesDisabled {
		// Experimental: the creator's access comes from a labelled ClusterRoleBinding.
		tuples = nil
	}
	if w.cfg.AllowMemberTuplesEnabled { // TODO: remove this flag once the feature is tested and stable
		tuples = append(tuples, []pmopenfgav1alpha1.Tuple{
			{
				Object:   "role:authenticated",
				Relation: "assignee",
				User:     "user:*",
			},
			{
				Object:   fmt.Sprintf("core_platform-mesh_io_account:%s/%s", lc.Spec.Owner.Cluster, lc.Spec.Owner.Name),
				Relation: "member",
				User:     "role:authenticated#assignee",
			},
		}...)
	}

	if result, err := controllerutil.CreateOrUpdate(ctx, orgsClient, &store, func() error {
		store.Spec = pmopenfgav1alpha1.StoreSpec{
			CoreModule: w.coreModule,
		}
		store.Spec.Tuples = tuples

		return nil
	}); err != nil {
		return subroutines.OK(), fmt.Errorf("unable to create/update store: %w", err)
	} else if result == controllerutil.OperationResultCreated || result == controllerutil.OperationResultUpdated {
		return subroutines.StopWithRequeue(5*time.Second, "store needed to be updated, requeuing"), nil
	}

	// Check if Store applied tuple changes
	for _, t := range tuples {
		if !slices.Contains(store.Status.ManagedTuples, t) {
			return subroutines.StopWithRequeue(5*time.Second, "store does not yet contain all specified tuples, requeuing"), nil
		}
	}

	if store.Status.StoreID == "" {
		// Store is not ready yet, requeue
		return subroutines.StopWithRequeue(5*time.Second, "store id is empty"), nil
	}

	// Publish the store before creator assignments can reconcile. AccountInfo is
	// already available during initialization and Account readiness may depend
	// on the assignment projector consuming this ID.
	if ai.Spec.FGA.Store.Id != store.Status.StoreID {
		before := ai.DeepCopy()
		ai.Spec.FGA.Store.Id = store.Status.StoreID
		if err := cluster.GetClient().Patch(ctx, &ai, ctrlruntimeclient.MergeFrom(before)); err != nil {
			return subroutines.OK(), fmt.Errorf("publishing organization store ID: %w", err)
		}
	}
	return subroutines.OK(), nil
}

// Terminate deletes the Store created during org init.
func (w *workspaceInitializer) Terminate(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	lc := obj.(*kcpcorev1alpha1.LogicalCluster)

	storeName := generateStoreName(lc)
	if storeName == "" {
		return subroutines.OK(), fmt.Errorf("failed to get workspace name")
	}

	orgsClient, err := w.kcpClientGetter.NewClientForLogicalCluster(ctx, config.OrgsClusterPath)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("getting orgs client: %w", err)
	}

	pending, err := deleteOrgResource(ctx, orgsClient, &pmopenfgav1alpha1.Store{}, storeName)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("deleting Store %s: %w", storeName, err)
	}
	if pending {
		return subroutines.StopWithRequeue(orgResourceDeleteRequeue, "waiting for Store to be deleted"), nil
	}

	// The deprecated Store a previous release created for the same org.
	//nolint:staticcheck // legacy kind served on purpose
	pending, err = deleteOrgResource(ctx, orgsClient, &pmcorev1alpha1.Store{}, storeName)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("deleting legacy Store %s: %w", storeName, err)
	}
	if pending {
		return subroutines.StopWithRequeue(orgResourceDeleteRequeue, "waiting for legacy Store to be deleted"), nil
	}

	return subroutines.OK(), nil
}

func generateStoreName(lc *kcpcorev1alpha1.LogicalCluster) string {
	if path, ok := lc.Annotations["kcp.io/path"]; ok {
		pathElements := strings.Split(path, ":")
		return pathElements[len(pathElements)-1]
	}
	return ""
}
