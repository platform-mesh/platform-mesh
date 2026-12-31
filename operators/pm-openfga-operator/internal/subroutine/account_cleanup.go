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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/subroutines"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// AccountCleanupFinalizer holds an Account until what OpenFGA keeps for it
// is gone.
const AccountCleanupFinalizer = "openfga.platform-mesh.io/account-cleanup"

// terminator is the part of the workspace subroutines that cleans up after a
// workspace, by its LogicalCluster.
type terminator interface {
	Terminate(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error)
}

// AccountCleanupSubroutine cleans up after an Account when it is deleted:
// the Store of an organization, the tuples of any other Account. Workspaces
// of flat WorkspaceTypes carry no terminator, so the Account in the
// workspace above, which stays reachable while the workspace goes, holds the
// finalizer instead. It runs the terminate step of the workspace
// subroutines on the LogicalCluster the Account's workspace has, as far as
// they read it: its path.
type AccountCleanupSubroutine struct {
	mgr   mcmanager.Manager
	org   terminator
	other terminator
}

func NewAccountCleanupSubroutine(mgr mcmanager.Manager, org, other terminator) *AccountCleanupSubroutine {
	return &AccountCleanupSubroutine{mgr: mgr, org: org, other: other}
}

var (
	_ subroutines.Processor = (*AccountCleanupSubroutine)(nil)
	_ subroutines.Finalizer = (*AccountCleanupSubroutine)(nil)
)

func (s *AccountCleanupSubroutine) GetName() string { return "AccountCleanupSubroutine" }

// Process does nothing: what the Account gets is written by the
// LogicalCluster controllers.
func (s *AccountCleanupSubroutine) Process(context.Context, ctrlruntimeclient.Object) (subroutines.Result, error) {
	return subroutines.OK(), nil
}

func (s *AccountCleanupSubroutine) Finalizers(ctrlruntimeclient.Object) []string {
	return []string{AccountCleanupFinalizer}
}

func (s *AccountCleanupSubroutine) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	lc, err := s.logicalClusterOf(ctx, account)
	if err != nil {
		return subroutines.OK(), err
	}
	if account.Spec.Type == pmcorev1alpha1.AccountTypeOrg {
		return s.org.Terminate(ctx, lc)
	}
	return s.other.Terminate(ctx, lc)
}

// logicalClusterOf returns the LogicalCluster of the Account's workspace as
// the terminate steps read it: with its path, the path of the workspace
// that holds the Account and the Account's name.
func (s *AccountCleanupSubroutine) logicalClusterOf(ctx context.Context, account *pmcorev1alpha1.Account) (*kcpcorev1alpha1.LogicalCluster, error) {
	cluster, err := s.mgr.ClusterFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("getting cluster from context: %w", err)
	}
	parent := &kcpcorev1alpha1.LogicalCluster{}
	if err := cluster.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, parent); err != nil {
		return nil, fmt.Errorf("getting the LogicalCluster that holds Account %s: %w", account.Name, err)
	}
	parentPath, ok := parent.Annotations[kcpcore.LogicalClusterPathAnnotationKey]
	if !ok {
		return nil, fmt.Errorf("LogicalCluster that holds Account %s has no path", account.Name)
	}
	return &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:        kcpcorev1alpha1.LogicalClusterName,
			Annotations: map[string]string{kcpcore.LogicalClusterPathAnnotationKey: parentPath + ":" + account.Name},
		},
	}, nil
}
