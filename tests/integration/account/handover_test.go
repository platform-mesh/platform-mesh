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
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/componentsready"
	"go.platform-mesh.io/account-operator/pkg/subroutines/manageaccountinfo"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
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

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// The handover tests are about when an Account is handed over to its user:
// Ready must mean that every operator working for the Account is done, not
// only the account-operator, and the Account must not be gone before every
// one of them has cleaned up.
//
// A workspace initializer and terminator gave that for free: kcp kept the
// workspace from Ready, and from being deleted, while they ran. The
// components that replaced them (go.platform-mesh.io/subroutines/component)
// report in a condition on the Account, and the account-operator has to wait
// for it. The handover component below is such a component, doing what the
// test tells it to through the gate: the pm-openfga-operator or the
// pm-keycloak-operator being slow, failing, or not running. The
// account-operator is configured to expect its condition, as it is deployed
// to expect theirs.
const (
	handoverPrefix    = "handover-"
	handoverFinalizer = "test.platform-mesh.io/handover"
	handoverCondition = "HandoverComponentReady"

	// handoverRequeue is how soon the handover component looks at an Account
	// again that it is not done with.
	handoverRequeue = 200 * time.Millisecond
	// held is how long a test watches an Account that must stay as it is.
	held = 3 * time.Second
	// prompt bounds how long an Account takes to follow its component. It is
	// well below the 30s after which the account-operator looks again by
	// itself, so the Account has to follow the component's condition.
	prompt = 15 * time.Second
)

// mode is what the handover component does for an Account.
type mode int

const (
	// done: its work is done.
	done mode = iota
	// busy: it is still working and asks to be called again.
	busy
	// failing: it returns an error.
	failing
	// down: it is not running; the Account is left alone.
	down
)

// gate is how a test tells the handover component what to do for an Account,
// by its name. An Account the gate knows nothing about is done at once.
type gate struct {
	mu         sync.Mutex
	process    map[string]mode
	terminate  map[string]mode
	terminated map[string]bool
}

func (g *gate) setProcess(name string, m mode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.process[name] = m
}

func (g *gate) setTerminate(name string, m mode) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.terminate[name] = m
}

func (g *gate) processMode(name string) mode {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.process[name]
}

func (g *gate) terminateMode(name string) mode {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.terminate[name]
}

func (g *gate) cleanedUp(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.terminated[name]
}

// gatedSubroutine does what the gate says for the Account whose workspace it
// is given.
type gatedSubroutine struct {
	gate *gate
}

func (s *gatedSubroutine) GetName() string { return "GatedSubroutine" }

func (s *gatedSubroutine) Process(_ context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	return act(s.gate.processMode(obj.(*kcpcorev1alpha1.LogicalCluster).Spec.Owner.Name))
}

func (s *gatedSubroutine) Terminate(_ context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	name := obj.(*kcpcorev1alpha1.LogicalCluster).Spec.Owner.Name
	res, err := act(s.gate.terminateMode(name))
	if err == nil && res.IsContinue() {
		s.gate.mu.Lock()
		s.gate.terminated[name] = true
		s.gate.mu.Unlock()
	}
	return res, err
}

func act(m mode) (subroutines.Result, error) {
	switch m {
	case busy:
		return subroutines.StopWithRequeue(0, "still working"), nil
	case failing:
		return subroutines.OK(), errors.New("failed on purpose")
	default:
		return subroutines.OK(), nil
	}
}

func setupHandoverComponent(t *testing.T, mgr mcmanager.Manager) *gate {
	t.Helper()
	g := &gate{process: map[string]mode{}, terminate: map[string]mode{}, terminated: map[string]bool{}}
	r := component.New(mgr, component.Options{
		Finalizer:     handoverFinalizer,
		ConditionType: handoverCondition,
		NewObject:     func() component.Object { return &pmcorev1alpha1.Account{} },
		// It works for every Account, as the account-operator is told to
		// expect its condition on every Account (setup).
		Applies:      func(obj component.Object) bool { return g.processMode(obj.GetName()) != down },
		Target:       accountTarget,
		Subroutines:  []subroutines.Subroutine{&gatedSubroutine{gate: g}},
		RequeueAfter: handoverRequeue,
	})
	require.NoError(t, mcbuilder.ControllerManagedBy(mgr).Named("HandoverComponent").For(&pmcorev1alpha1.Account{}).Complete(r))
	return g
}

// --- the tests ---------------------------------------------------------------

// parent is a workspace Accounts are created in.
type parent struct {
	// path of the workspace under orgs, empty for orgs itself.
	path  string
	cl    ctrlruntimeclient.Client
	watch ctrlruntimeclient.WithWatch
	// typ is the type of the Accounts created in it.
	typ pmcorev1alpha1.AccountType
}

func (p parent) child(name string) string {
	if p.path == "" {
		return name
	}
	return p.path + ":" + name
}

func testHandover(t *testing.T, e *env) {
	orgs := parent{cl: e.orgs, watch: e.orgsWatch, typ: pmcorev1alpha1.AccountTypeOrg}
	org := parent{path: defaultOrg, cl: e.defaultOrg, watch: e.defaultOrgWatch, typ: pmcorev1alpha1.AccountTypeAccount}

	for _, tc := range []struct {
		name, slug string
		run        func(t *testing.T, e *env, p parent, name string)
	}{
		{"ReadyWaitsForBusyComponent", "busy", func(t *testing.T, e *env, p parent, name string) {
			testReadyWaitsForComponent(t, e, p, name, busy, "Progressing")
		}},
		{"ReadyWaitsForFailingComponent", "failing", func(t *testing.T, e *env, p parent, name string) {
			testReadyWaitsForComponent(t, e, p, name, failing, "Error")
		}},
		{"ReadyWaitsForComponentThatIsDown", "down", testReadyWaitsForComponentThatIsDown},
		{"ReadyFollowsComponentAfterwards", "afterwards", testReadyFollowsComponentAfterwards},
		{"DeletionWaitsForComponent", "deletion", testDeletionWaitsForComponent},
		{"DeletedWhileProvisioning", "unfinished", testDeletedWhileProvisioning},
	} {
		for _, p := range []parent{orgs, org} {
			t.Run(tc.name+"/"+string(p.typ), func(t *testing.T) {
				t.Parallel()
				tc.run(t, e, p, handoverPrefix+tc.slug+"-"+string(p.typ))
			})
		}
	}
	t.Run("ManyAccountsAtOnce", func(t *testing.T) {
		t.Parallel()
		testManyAccountsAtOnce(t, e, org)
	})
}

// testReadyWaitsForComponent: while the component is not done with an
// Account (busy, or failing), the Account is not Ready, although the
// account-operator is done and the workspace is there; and it is Ready
// promptly once the component is done.
func testReadyWaitsForComponent(t *testing.T, e *env, p parent, name string, how mode, reason string) {
	ctx := t.Context()
	e.gate.setProcess(name, how)
	history := wait.Record(t, p.watch, &pmcorev1alpha1.AccountList{}, name)
	createAccount(t, p, name)

	// The account-operator is done with its part: it got to waiting for the
	// component, and says which one.
	acc := &pmcorev1alpha1.Account{}
	wait.Eventually(t, func() (bool, string) {
		if err := p.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		own := meta.FindStatusCondition(acc.Status.Conditions, handoverCondition)
		waiting := meta.FindStatusCondition(acc.Status.Conditions, componentsready.Name)
		ok := own != nil && own.Status == metav1.ConditionFalse && own.Reason == reason &&
			waiting != nil && waiting.Status == metav1.ConditionFalse && strings.Contains(waiting.Message, handoverCondition)
		return ok, wait.Conditions(acc.Status.Conditions)
	}, defaultTestTimeout*2, defaultTickInterval, "Account %s should wait for %s", name, handoverCondition)
	require.NoError(t, wait.CheckWorkspaceReady(ctx, p.cl, name), "the workspace is Ready; only the component holds the Account back")

	wait.Never(t, func() (bool, string) { return accountReady(ctx, p.cl, name) }, held, defaultTickInterval, "Account %s must not be Ready while its component is not done", name)

	e.gate.setProcess(name, done)
	requireReadyAndUsable(t, e, p, name)
	require.NoError(t, history.CheckHandover(handoverCondition))
}

// testReadyWaitsForComponentThatIsDown: an Account created while the
// component is not running is not Ready either. Nothing on the Account tells
// that the component still has to come; the account-operator knows from its
// configuration which conditions to expect.
func testReadyWaitsForComponentThatIsDown(t *testing.T, e *env, p parent, name string) {
	ctx := t.Context()
	e.gate.setProcess(name, down)
	history := wait.Record(t, p.watch, &pmcorev1alpha1.AccountList{}, name)
	createAccount(t, p, name)

	// The account-operator is done with its part.
	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		if err := p.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		return meta.IsStatusConditionTrue(acc.Status.Conditions, manageaccountinfo.ManageAccountInfoSubroutineName), wait.Conditions(acc.Status.Conditions)
	}, defaultTestTimeout*2, defaultTickInterval, "the account-operator should be done with Account %s", name)

	wait.Never(t, func() (bool, string) { return accountReady(ctx, p.cl, name) }, held, defaultTickInterval, "Account %s must not be Ready while its component is down", name)

	// The component comes up and finds the Account.
	e.gate.setProcess(name, done)
	poke(t, p.cl, name)
	requireReadyAndUsable(t, e, p, name)
	require.NoError(t, history.CheckHandover(handoverCondition))
}

// testReadyFollowsComponentAfterwards: Ready keeps meaning that the Account
// can be used. When the component is not done any more, after the Account
// was handed over, the Account is not Ready, and it is again once the
// component is.
func testReadyFollowsComponentAfterwards(t *testing.T, e *env, p parent, name string) {
	ctx := t.Context()
	createAccount(t, p, name)
	requireReadyAndUsable(t, e, p, name)

	e.gate.setProcess(name, busy)
	poke(t, p.cl, name)
	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		if err := p.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		ok := meta.IsStatusConditionFalse(acc.Status.Conditions, handoverCondition) && meta.IsStatusConditionFalse(acc.Status.Conditions, "Ready")
		return ok, wait.Conditions(acc.Status.Conditions)
	}, prompt, defaultTickInterval, "Account %s should not be Ready once its component is not done any more", name)

	e.gate.setProcess(name, done)
	requireReadyAndUsable(t, e, p, name)
}

// testDeletionWaitsForComponent: a deleted Account stays until the component
// has cleaned up, also when the account-operator is done and the workspace
// is gone.
func testDeletionWaitsForComponent(t *testing.T, e *env, p parent, name string) {
	ctx := t.Context()
	key := ctrlruntimeclient.ObjectKey{Name: name}
	createAccount(t, p, name)
	requireReadyAndUsable(t, e, p, name)

	e.gate.setTerminate(name, busy)
	require.NoError(t, p.cl.Delete(ctx, &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: name}}))

	// The account-operator is done with its part: the workspace is gone, and
	// only the component's finalizer is left.
	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		if err := p.cl.Get(ctx, key, acc); err != nil {
			return false, err.Error()
		}
		if err := wait.CheckGone(p.cl.Get(ctx, key, &kcptenancyv1alpha1.Workspace{}), "workspace "+name); err != nil {
			return false, err.Error()
		}
		return slices.Equal(acc.Finalizers, []string{handoverFinalizer}), fmt.Sprintf("finalizers %v", acc.Finalizers)
	}, wait.Timeout, defaultTickInterval, "only the component should hold Account %s", name)

	wait.Never(t, func() (bool, string) {
		err := p.cl.Get(ctx, key, &pmcorev1alpha1.Account{})
		return apierrors.IsNotFound(err), "it is gone"
	}, held, defaultTickInterval, "Account %s must stay while its component cleans up", name)
	require.False(t, e.gate.cleanedUp(name))

	e.gate.setTerminate(name, done)
	requireGone(t, p, name, prompt)
	assert.True(t, e.gate.cleanedUp(name), "the component cleaned up before the Account was gone")
}

// testDeletedWhileProvisioning: an Account deleted before its component was
// done was never Ready, and goes once the component has cleaned up what it
// began.
func testDeletedWhileProvisioning(t *testing.T, e *env, p parent, name string) {
	ctx := t.Context()
	e.gate.setProcess(name, busy)
	history := wait.Record(t, p.watch, &pmcorev1alpha1.AccountList{}, name)
	createAccount(t, p, name)

	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		if err := p.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		own := meta.FindStatusCondition(acc.Status.Conditions, handoverCondition)
		return own != nil && own.Reason == "Progressing", wait.Conditions(acc.Status.Conditions)
	}, defaultTestTimeout*2, defaultTickInterval, "the component should be working on Account %s", name)

	require.NoError(t, p.cl.Delete(ctx, &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: name}}))
	requireGone(t, p, name, wait.Timeout)
	assert.True(t, e.gate.cleanedUp(name), "the component cleaned up before the Account was gone")
	require.NoError(t, history.CheckNeverReady())
}

// testManyAccountsAtOnce: with several Accounts in the making at once, the
// account-operator and the component writing to each of them, none is handed
// over early and none loses what either of them wrote.
func testManyAccountsAtOnce(t *testing.T, e *env, p parent) {
	ctx := t.Context()
	const count = 10
	names := make([]string, count)
	histories := make([]*wait.History, count)
	for i := range names {
		names[i] = fmt.Sprintf("%smany-%d", handoverPrefix, i)
		e.gate.setProcess(names[i], busy)
		histories[i] = wait.Record(t, p.watch, &pmcorev1alpha1.AccountList{}, names[i])
	}
	for _, name := range names {
		createAccount(t, p, name)
	}
	// The components get done one after the other, while Accounts are at
	// every stage.
	for _, name := range names {
		time.Sleep(150 * time.Millisecond)
		e.gate.setProcess(name, done)
	}

	for i, name := range names {
		requireReadyAndUsable(t, e, p, name)
		require.NoError(t, histories[i].CheckHandover(handoverCondition))

		acc := &pmcorev1alpha1.Account{}
		require.NoError(t, p.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc))
		assert.Contains(t, acc.Finalizers, "account.core.platform-mesh.io/finalizer", "the account-operator's finalizer on %s", name)
		assert.Contains(t, acc.Finalizers, handoverFinalizer, "the component's finalizer on %s", name)
	}
}

// --- helpers -----------------------------------------------------------------

func createAccount(t *testing.T, p parent, name string) {
	t.Helper()
	creator := "creator@example.com"
	require.NoError(t, p.cl.Create(t.Context(), &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       pmcorev1alpha1.AccountSpec{Type: p.typ, Creator: &creator},
	}))
}

// accountReady reports whether the Account is Ready, for wait.Never.
func accountReady(ctx context.Context, cl ctrlruntimeclient.Client, name string) (bool, string) {
	acc := &pmcorev1alpha1.Account{}
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
		return false, ""
	}
	return meta.IsStatusConditionTrue(acc.Status.Conditions, "Ready"), "it is Ready:\n" + wait.Conditions(acc.Status.Conditions)
}

// requireReadyAndUsable waits until the Account is Ready, promptly, and then
// checks at once, without waiting any further, what Ready promises: the
// component is done and holds its finalizer, the workspace is Ready, and it
// has its AccountInfo.
func requireReadyAndUsable(t *testing.T, e *env, p parent, name string) {
	t.Helper()
	ctx := t.Context()
	acc := &pmcorev1alpha1.Account{}
	wait.Eventually(t, func() (bool, string) {
		if err := p.cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		return meta.IsStatusConditionTrue(acc.Status.Conditions, "Ready"), wait.Conditions(acc.Status.Conditions)
	}, prompt, defaultTickInterval, "Account %s should be Ready", name)

	require.True(t, meta.IsStatusConditionTrue(acc.Status.Conditions, handoverCondition), "Account %s is Ready, its component is not:\n%s", name, wait.Conditions(acc.Status.Conditions))
	require.True(t, controllerutil.ContainsFinalizer(acc, handoverFinalizer), "Account %s is Ready without the finalizer of its component: %v", name, acc.Finalizers)
	require.NoError(t, wait.CheckWorkspaceReady(ctx, p.cl, name), "Account %s is Ready", name)
	info := &pmcorev1alpha1.AccountInfo{}
	require.NoError(t, e.workspace(t, p.child(name)).Get(ctx, ctrlruntimeclient.ObjectKey{Name: manageaccountinfo.DefaultAccountInfoName}, info), "Account %s is Ready", name)
	require.Equal(t, name, info.Spec.Account.Name)
}

func requireGone(t *testing.T, p parent, name string, timeout time.Duration) {
	t.Helper()
	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		err := p.cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, acc)
		if err == nil {
			return false, fmt.Sprintf("finalizers %v", acc.Finalizers)
		}
		return apierrors.IsNotFound(err), err.Error()
	}, timeout, defaultTickInterval, "Account %s should be gone", name)
}

// poke changes the Account without changing what it asks for, so that
// whoever watches it looks at it again: what a component does by itself when
// it starts.
func poke(t *testing.T, cl ctrlruntimeclient.Client, name string) {
	t.Helper()
	ctx := t.Context()
	acc := &pmcorev1alpha1.Account{}
	require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc))
	patch := ctrlruntimeclient.MergeFrom(acc.DeepCopy())
	if acc.Annotations == nil {
		acc.Annotations = map[string]string{}
	}
	acc.Annotations["test.platform-mesh.io/poke"] = time.Now().Format(time.RFC3339Nano)
	require.NoError(t, cl.Patch(ctx, acc, patch))
}
