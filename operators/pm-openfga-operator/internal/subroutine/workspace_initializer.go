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
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	iclient "go.platform-mesh.io/pm-openfga-operator/internal/client"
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

// NewWorkspaceInitializer reads the core module from cfg.CoreModulePath; without a path it is the one built into the
// component (pmopenfgaoperator.CoreModule).
func NewWorkspaceInitializer(cfg config.Config, mgr mcmanager.Manager, kcpClientGetter iclient.KCPClientGetter) (*workspaceInitializer, error) {
	res := []byte(pmopenfgaoperator.CoreModule)
	if cfg.CoreModulePath != "" {
		var err error
		res, err = os.ReadFile(cfg.CoreModulePath)
		if err != nil {
			return nil, fmt.Errorf("reading core module: %w", err)
		}
	}

	return &workspaceInitializer{
		kcpClientGetter: kcpClientGetter,
		coreModule:      string(res),
		initializerName: cfg.InitializerName(),
		mgr:             mgr,
		cfg:             cfg,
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
	store := pmopenfgav1alpha1.Store{
		ObjectMeta: metav1.ObjectMeta{Name: generateStoreName(lc)},
	}

	tuples := authenticatedMembershipTuples(lc)

	if result, err := controllerutil.CreateOrUpdate(ctx, orgsClient, &store, func() error {
		store.Spec.CoreModule = w.coreModule
		store.Spec.Tuples = reconcileAuthenticatedMembership(store.Spec.Tuples, tuples, w.cfg.AllowMemberTuplesEnabled)
		return nil
	}); err != nil {
		return subroutines.OK(), fmt.Errorf("unable to create/update store: %w", err)
	} else if result == controllerutil.OperationResultCreated || result == controllerutil.OperationResultUpdated {
		return subroutines.StopWithRequeue(5*time.Second, "store needed to be updated, requeuing"), nil
	}

	// Check if Store applied tuple changes
	for _, t := range tuples {
		if slices.Contains(store.Status.ManagedTuples, t) != w.cfg.AllowMemberTuplesEnabled {
			return subroutines.StopWithRequeue(5*time.Second, "waiting for Store to reconcile authenticated membership"), nil
		}
	}

	if store.Status.StoreID == "" {
		// Store is not ready yet, requeue
		return subroutines.StopWithRequeue(5*time.Second, "store id is empty"), nil
	}

	if ai.Spec.FGA.Store.Id != store.Status.StoreID {
		before := ai.DeepCopy()
		ai.Spec.FGA.Store.Id = store.Status.StoreID
		if err := cluster.GetClient().Patch(ctx, &ai, ctrlruntimeclient.MergeFrom(before)); err != nil {
			return subroutines.OK(), fmt.Errorf("publishing the organization’s store ID: %w", err)
		}
	}
	return subroutines.OK(), nil
}

func authenticatedMembershipTuples(lc *kcpcorev1alpha1.LogicalCluster) []pmopenfgav1alpha1.Tuple {
	if lc.Spec.Owner == nil {
		return nil
	}
	return []pmopenfgav1alpha1.Tuple{
		{Object: "role:authenticated", Relation: "assignee", User: "user:*"},
		{
			Object:   fmt.Sprintf("core_platform-mesh_io_account:%s/%s", lc.Spec.Owner.Cluster, lc.Spec.Owner.Name),
			Relation: "member",
			User:     "role:authenticated#assignee",
		},
	}
}

func reconcileAuthenticatedMembership(current, owned []pmopenfgav1alpha1.Tuple, enabled bool) []pmopenfgav1alpha1.Tuple {
	if !enabled {
		return slices.DeleteFunc(current, func(tuple pmopenfgav1alpha1.Tuple) bool {
			return slices.Contains(owned, tuple)
		})
	}
	for _, tuple := range owned {
		if !slices.Contains(current, tuple) {
			current = append(current, tuple)
		}
	}
	return current
}

// WorkspaceMembership reconciles the initializer's optional tuples after the
// workspace has finished initialization.
type WorkspaceMembership struct {
	Enabled      bool
	ClientGetter iclient.KCPClientGetter
}

func (w *WorkspaceMembership) GetName() string { return "WorkspaceMembership" }

func (w *WorkspaceMembership) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	lc := obj.(*kcpcorev1alpha1.LogicalCluster)
	c, err := w.ClientGetter.NewClientForLogicalCluster(ctx, config.OrgsClusterPath)
	if err != nil {
		return subroutines.OK(), err
	}
	var store pmopenfgav1alpha1.Store
	if err := c.Get(ctx, ctrlruntimeclient.ObjectKey{Name: generateStoreName(lc)}, &store); err != nil {
		return subroutines.OK(), ctrlruntimeclient.IgnoreNotFound(err)
	}
	if !store.DeletionTimestamp.IsZero() {
		return subroutines.OK(), nil
	}
	before := store.DeepCopy()
	store.Spec.Tuples = reconcileAuthenticatedMembership(store.Spec.Tuples, authenticatedMembershipTuples(lc), w.Enabled)
	if slices.Equal(store.Spec.Tuples, before.Spec.Tuples) {
		return subroutines.OK(), nil
	}
	patch := ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})
	return subroutines.OK(), c.Patch(ctx, &store, patch)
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
