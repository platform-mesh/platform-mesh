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

package account

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/manageaccountinfo"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/accountworkspace"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"
	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/component"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcore "github.com/kcp-dev/sdk/apis/core"
)

// The test component works for the Accounts named test-component-*, the way
// the pm-openfga-operator and the pm-keycloak-operator do for theirs: on the
// manager of the account-operator, that is through core.platform-mesh.io.
const (
	testComponentPrefix    = "test-component-"
	testComponentFinalizer = "test.platform-mesh.io/component"
	testComponentCondition = "TestComponentReady"
)

// recorder records what the test component's subroutine saw.
type recorder struct {
	mu        sync.Mutex
	processed []string
	finalized []string
}

func (r *recorder) add(list *[]string, v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(*list, v) {
		*list = append(*list, v)
	}
}

func (r *recorder) has(list *[]string, v string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(*list, v)
}

// recordingSubroutine reads the AccountInfo of the Account's workspace from
// the cluster in its context, which must be that workspace, and records the
// path of the LogicalCluster it was given.
type recordingSubroutine struct {
	mgr mcmanager.Manager
	rec *recorder
}

func (s *recordingSubroutine) GetName() string { return "RecordingSubroutine" }

func (s *recordingSubroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	cl, err := s.mgr.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), err
	}
	info := &pmcorev1alpha1.AccountInfo{}
	if err := cl.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: manageaccountinfo.DefaultAccountInfoName}, info); err != nil {
		if apierrors.IsNotFound(err) {
			return subroutines.StopWithRequeue(0, "AccountInfo not there yet"), nil
		}
		return subroutines.OK(), err
	}
	path := obj.GetAnnotations()[kcpcore.LogicalClusterPathAnnotationKey]
	if info.Spec.Account.Path != path {
		return subroutines.OK(), fmt.Errorf("context is the workspace of %q, the LogicalCluster says %q", info.Spec.Account.Path, path)
	}
	s.rec.add(&s.rec.processed, path)
	return subroutines.OK(), nil
}

func (s *recordingSubroutine) Terminate(_ context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	s.rec.add(&s.rec.finalized, obj.GetAnnotations()[kcpcore.LogicalClusterPathAnnotationKey])
	return subroutines.OK(), nil
}

// accountTarget is the Target of a component of this suite: the workspace of
// the Account, as the pm-openfga-operator and the pm-keycloak-operator find
// theirs.
func accountTarget(ctx context.Context, cl ctrlruntimeclient.Client, cluster multicluster.ClusterName, obj component.Object) (component.Target, error) {
	ws, err := accountworkspace.Get(ctx, cl, logicalcluster.Name(cluster), obj.GetName())
	if err != nil {
		return component.Target{}, err
	}
	return component.Target{Object: ws.LogicalCluster, Cluster: multicluster.ClusterName(ws.Cluster), Ready: ws.Ready, Reason: "workspace not Ready"}, nil
}

func setupTestComponent(t *testing.T, mgr mcmanager.Manager) *recorder {
	t.Helper()
	rec := &recorder{}
	r := component.New(mgr, component.Options{
		Finalizer:     testComponentFinalizer,
		ConditionType: testComponentCondition,
		NewObject:     func() component.Object { return &pmcorev1alpha1.Account{} },
		Applies:       func(obj component.Object) bool { return strings.HasPrefix(obj.GetName(), testComponentPrefix) },
		Target:        accountTarget,
		Subroutines:   []subroutines.Subroutine{&recordingSubroutine{mgr: mgr, rec: rec}},
	})
	require.NoError(t, mcbuilder.ControllerManagedBy(mgr).Named("TestComponent").For(&pmcorev1alpha1.Account{}).Complete(r))
	return rec
}

// testComponentWorksForAccount: a component keeps its finalizer and its
// condition on the Account, works in the Account's workspace, holds the
// Account back from Ready until it is done, and cleans up when the Account
// is deleted.
func testComponentWorksForAccount(t *testing.T, e *env) {
	ctx := t.Context()
	name := testComponentPrefix + "a"
	creator := "creator@example.com"
	require.NoError(t, e.defaultOrg.Create(ctx, &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeAccount, Creator: &creator},
	}))

	acc := &pmcorev1alpha1.Account{}
	wait.Eventually(t, func() (bool, string) {
		if err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		return meta.IsStatusConditionTrue(acc.Status.Conditions, "Ready"), fmt.Sprintf("conditions: %v", acc.Status.Conditions)
	}, defaultTestTimeout*2, defaultTickInterval, "Account %s should be Ready", name)

	assert.True(t, controllerutil.ContainsFinalizer(acc, testComponentFinalizer))
	assert.True(t, meta.IsStatusConditionTrue(acc.Status.Conditions, testComponentCondition), "Ready waits for the component")
	path := "root:orgs:" + defaultOrg + ":" + name
	assert.True(t, e.component.has(&e.component.processed, path), "the component worked in the Account's workspace")

	require.NoError(t, e.defaultOrg.Delete(ctx, acc))
	wait.Eventually(t, func() (bool, string) {
		err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &pmcorev1alpha1.Account{})
		return apierrors.IsNotFound(err), fmt.Sprintf("%v", err)
	}, wait.Timeout, defaultTickInterval, "Account %s should be gone", name)
	assert.True(t, e.component.has(&e.component.finalized, path), "the component cleaned up before the Account was gone")
}
