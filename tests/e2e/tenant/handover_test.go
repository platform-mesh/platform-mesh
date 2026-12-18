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

package tenant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/gateway"
	"go.platform-mesh.io/platform-mesh/tests/framework/iam"
	"go.platform-mesh.io/platform-mesh/tests/framework/keycloak"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// What the operators working for an Account besides the account-operator
	// report on it, and hold it with: the pm-openfga-operator for every
	// Account, the pm-keycloak-operator for an organization.
	authorizationReady   = "AuthorizationReady"
	identityReady        = "IdentityReady"
	authorizationHold    = "openfga.platform-mesh.io/account"
	identityHold         = "keycloak.platform-mesh.io/org"
	accountInfoName      = "account"
	handoverPassword     = "MyPass1234"
	handoverTick         = 100 * time.Millisecond
	handoverGrace        = time.Minute
	handoverCheckTimeout = 20 * time.Second
)

// TestUsableOnceReady: an organization and an account are handed over to
// their user when they are reported Ready, and gone when they are reported
// gone. Whatever the user does next has to work at that moment, not a while
// later: nothing here waits after Ready other than to measure how late
// something was.
//
// For the organization: its workspace, authorization store, AccountInfo and
// Keycloak realm, the creator in the realm, their login, kcp and the IAM service
// taking their token, and their right to create an account. For the
// account: its workspace, the creator's access to it through kcp, the IAM
// service and the access review of the portal, and their right to create an
// account below it. For both, that Ready was never reported before the
// pm-openfga-operator and the pm-keycloak-operator had reported, and never
// taken back.
//
// On deletion: once the Account is gone, so are its workspace, and for the
// organization its realm, its store and its identity provider configuration.
func TestUsableOnceReady(t *testing.T) {
	const account = "team"
	ctx := t.Context()
	inst := pm.Env(t)
	kcp := pm.KCP(t, "")
	kc := pm.Keycloak(t)

	// Runs share the cluster: each gets an organization and a user of its own.
	id := rand.String(8)
	org := "e2e-handover-" + id
	owner := fmt.Sprintf("owner-%s@example.com", id)
	orgPath := tenant.OrganizationPath(org)
	accountPath := tenant.AccountPath(org, account)
	t.Logf("organization %s, owner %s", org, owner)

	orgs := tenant.Client(t, kcp, tenant.OrgsPath)
	t.Cleanup(func() {
		// The context of the test is done by now. The organization is
		// only asked to go; its realm, with the user, goes with it.
		err := orgs.Delete(context.Background(), &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: org}})
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting organization %s: %v", org, err)
		}
	})

	// --- the organization ----------------------------------------------------

	orgHistory := wait.Record(t, watchClient(t, kcp, tenant.OrgsPath), &pmcorev1alpha1.AccountList{}, org)
	_, err := tenant.ApplyOrganization(ctx, kcp, org, owner)
	require.True(t, err == nil || errors.Is(err, tenant.ErrNotReady), "creating organization %s: %v", org, err)
	created := wait.For(t, tenant.OrganizationTimeout, handoverTick, "organization "+org+" should be Ready", func() (*pmcorev1alpha1.Account, error) {
		return tenant.GetOrganization(ctx, kcp, org)
	})

	// The Account itself says who is done with it.
	for _, typ := range []string{authorizationReady, identityReady} {
		require.True(t, meta.IsStatusConditionTrue(created.Status.Conditions, typ), "organization %s is Ready without %s:\n%s", org, typ, wait.Conditions(created.Status.Conditions))
	}
	for _, finalizer := range []string{authorizationHold, identityHold} {
		require.True(t, controllerutil.ContainsFinalizer(created, finalizer), "organization %s is Ready without the finalizer %s: %v", org, finalizer, created.Finalizers)
	}

	// The watch of the account starts before anyone can create it.
	accountHistory := wait.Record(t, watchClient(t, kcp, orgPath), &pmcorev1alpha1.AccountList{}, account)

	var ownerToken string
	ready := newHandover(t, "organization "+org+" was Ready")
	ready.check("its workspace is Ready", func(ctx context.Context) error {
		return wait.CheckWorkspaceReady(ctx, orgs, org)
	})
	ready.check("it has its authorization store and its AccountInfo", func(ctx context.Context) error {
		store := &pmopenfgav1alpha1.Store{}
		if err := orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: org}, store); err != nil {
			return err
		}
		if store.Status.StoreID == "" {
			return errors.New("the Store has no ID")
		}
		info, err := accountInfo(ctx, kcp, orgPath)
		if err != nil {
			return err
		}
		if info.Spec.Organization.Path != orgPath {
			return fmt.Errorf("the AccountInfo names the organization %q", info.Spec.Organization.Path)
		}
		return nil
	})
	ready.check("its Keycloak realm has the creator", func(ctx context.Context) error {
		if has, err := kc.HasRealm(ctx, org); err != nil || !has {
			return fmt.Errorf("realm %s: there %t, %v", org, has, err)
		}
		_, err := kc.User(ctx, org, owner)
		return err
	})
	ready.check("its creator lists its accounts", func(ctx context.Context) error {
		asOwner, err := tenant.NewClient(tenant.As(kcp, owner), orgPath)
		if err != nil {
			return err
		}
		return asOwner.List(ctx, &pmcorev1alpha1.AccountList{})
	})
	ready.check("its creator creates an account", func(ctx context.Context) error {
		_, err := tenant.ApplyAccount(ctx, kcp, org, account, owner)
		if errors.Is(err, tenant.ErrNotReady) {
			return nil
		}
		return err
	})
	ready.check("its creator logs in, and kcp and the IAM service take the token", func(ctx context.Context) error {
		// The creator was invited and sets a password on the first
		// login; EnsureUser does that for them.
		if _, err := kc.EnsureUser(ctx, org, keycloak.User{Email: owner, FirstName: "Owner", LastName: "User", Password: handoverPassword}); err != nil {
			return err
		}
		token, err := tenant.Login(ctx, kcp, kc, org, owner, handoverPassword)
		if err != nil {
			return err
		}
		byToken, err := tenant.NewClient(tenant.WithToken(kcp, token), orgPath)
		if err != nil {
			return err
		}
		if err := byToken.List(ctx, &pmcorev1alpha1.AccountList{}); err != nil {
			return fmt.Errorf("kcp, with the token: %w", err)
		}
		who, err := iam.WhoAmI(ctx, inst, org, token)
		if err != nil {
			return fmt.Errorf("the IAM service, with the token: %w", err)
		}
		if who != owner {
			return fmt.Errorf("the IAM service takes %s for %q", owner, who)
		}
		ownerToken = token
		return nil
	})
	ready.wait()
	require.NoError(t, orgHistory.CheckHandover(authorizationReady, identityReady))
	require.NotEmpty(t, ownerToken, "the creator of organization %s could not log in", org)

	// --- the account ---------------------------------------------------------

	orgClient := tenant.Client(t, kcp, orgPath)
	created = wait.For(t, tenant.AccountTimeout, handoverTick, "account "+account+" in "+orgPath+" should be Ready", func() (*pmcorev1alpha1.Account, error) {
		return tenant.GetAccount(ctx, kcp, org, account)
	})
	require.True(t, meta.IsStatusConditionTrue(created.Status.Conditions, authorizationReady), "account %s is Ready without %s:\n%s", account, authorizationReady, wait.Conditions(created.Status.Conditions))
	require.True(t, controllerutil.ContainsFinalizer(created, authorizationHold), "account %s is Ready without the finalizer %s: %v", account, authorizationHold, created.Finalizers)

	ready = newHandover(t, "account "+accountPath+" was Ready")
	ready.check("its workspace is Ready", func(ctx context.Context) error {
		return wait.CheckWorkspaceReady(ctx, orgClient, account)
	})
	ready.check("it has its AccountInfo", func(ctx context.Context) error {
		info, err := accountInfo(ctx, kcp, accountPath)
		if err != nil {
			return err
		}
		if info.Spec.Account.Path != accountPath || info.Spec.Organization.Path != orgPath {
			return fmt.Errorf("the AccountInfo names the account %q of the organization %q", info.Spec.Account.Path, info.Spec.Organization.Path)
		}
		return nil
	})
	ready.check("its creator reads in it", func(ctx context.Context) error {
		asOwner, err := tenant.NewClient(tenant.As(kcp, owner), accountPath)
		if err != nil {
			return err
		}
		return asOwner.List(ctx, &pmcorev1alpha1.AccountInfoList{})
	})
	ready.check("its creator reads in it with their token", func(ctx context.Context) error {
		byToken, err := tenant.NewClient(tenant.WithToken(kcp, ownerToken), accountPath)
		if err != nil {
			return err
		}
		return byToken.List(ctx, &pmcorev1alpha1.AccountInfoList{})
	})
	ready.check("its creator creates an account below it", func(ctx context.Context) error {
		_, err := tenant.ApplyAccountIn(ctx, kcp, accountPath, "sub", owner)
		if errors.Is(err, tenant.ErrNotReady) {
			return nil
		}
		return err
	})
	ready.check("the IAM service lists its creator as owner", func(ctx context.Context) error {
		roles, err := iam.Roles(ctx, inst, org, account, ownerToken)
		if err != nil {
			return err
		}
		if !slices.Contains(roles[owner], iam.RoleOwner) {
			return fmt.Errorf("the roles of the account are %v", roles)
		}
		return nil
	})
	ready.check("the access review lists it to its creator", func(ctx context.Context) error {
		accounts, err := gateway.AccessibleAccounts(ctx, inst, org, orgPath, ownerToken)
		if err != nil {
			return err
		}
		for _, a := range accounts {
			if a.Path == accountPath && a.Ready {
				return nil
			}
		}
		return fmt.Errorf("the accounts of %s are %v", owner, accounts)
	})
	ready.wait()
	require.NoError(t, accountHistory.CheckHandover(authorizationReady))

	// --- deletion ------------------------------------------------------------

	// The account below goes first; it is not what is looked at here.
	wait.Eventually(t, func() (bool, string) {
		if err := tenant.DeleteAccountIn(ctx, kcp, accountPath, "sub"); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, tenant.AccountTimeout, time.Second, "account sub in %s should be gone", accountPath)

	requireAccountGone(t, orgClient, account, tenant.AccountTimeout)
	gone := newHandover(t, "account "+accountPath+" was gone")
	gone.check("its workspace is gone", func(ctx context.Context) error {
		return wait.CheckGone(orgClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: account}, &kcptenancyv1alpha1.Workspace{}), "workspace "+account)
	})
	gone.check("the access review does not list it any more", func(ctx context.Context) error {
		accounts, err := gateway.AccessibleAccounts(ctx, inst, org, orgPath, ownerToken)
		if err != nil {
			return err
		}
		for _, a := range accounts {
			if strings.HasPrefix(a.Path, accountPath) {
				return fmt.Errorf("the accounts of %s are %v", owner, accounts)
			}
		}
		return nil
	})
	gone.wait()

	requireAccountGone(t, orgs, org, tenant.OrganizationTimeout)
	gone = newHandover(t, "organization "+org+" was gone")
	gone.check("its workspace is gone", func(ctx context.Context) error {
		return wait.CheckGone(orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: org}, &kcptenancyv1alpha1.Workspace{}), "workspace "+org)
	})
	gone.check("its Keycloak realm is gone", func(ctx context.Context) error {
		has, err := kc.HasRealm(ctx, org)
		if err != nil {
			return err
		}
		if has {
			return fmt.Errorf("realm %s is still there", org)
		}
		return nil
	})
	gone.check("its authorization store is gone", func(ctx context.Context) error {
		return wait.CheckGone(orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: org}, &pmopenfgav1alpha1.Store{}), "store "+org)
	})
	gone.check("its identity provider configuration is gone", func(ctx context.Context) error {
		return wait.CheckGone(orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: org}, &pmkeycloakv1alpha1.IdentityProviderConfiguration{}), "identity provider configuration "+org)
	})
	gone.wait()
}

// handover checks what has to hold at the moment something was reported:
// an Account Ready, or gone. Every check starts at once, at that moment, and
// passes only if its first attempt does. One that fails is tried again for
// handoverGrace, only to tell how late it was.
type handover struct {
	t    *testing.T
	when string
	wg   sync.WaitGroup
}

func newHandover(t *testing.T, when string) *handover {
	return &handover{t: t, when: when}
}

// check starts the check what; wait returns when all of them are done.
func (h *handover) check(what string, check func(ctx context.Context) error) {
	start := time.Now()
	attempt := func() error {
		ctx, cancel := context.WithTimeout(h.t.Context(), handoverCheckTimeout)
		defer cancel()
		return check(ctx)
	}
	h.wg.Go(func() {
		first := attempt()
		if first == nil {
			return
		}
		for time.Since(start) < handoverGrace && h.t.Context().Err() == nil {
			time.Sleep(handoverTick)
			if attempt() == nil {
				h.t.Errorf("when %s, this did not hold yet: %s. It did %s later. At first: %v", h.when, what, time.Since(start).Round(10*time.Millisecond), first)
				return
			}
		}
		h.t.Errorf("when %s, this did not hold: %s, and not within %s either: %v", h.when, what, handoverGrace, first)
	})
}

func (h *handover) wait() { h.wg.Wait() }

func watchClient(t *testing.T, kcp *rest.Config, path string) ctrlruntimeclient.WithWatch {
	t.Helper()
	cl, err := pm.NewWatchClient(pm.Workspace(kcp, path))
	require.NoError(t, err)
	return cl
}

// accountInfo is the AccountInfo of the workspace at path.
func accountInfo(ctx context.Context, kcp *rest.Config, path string) (*pmcorev1alpha1.AccountInfo, error) {
	cl, err := tenant.NewClient(kcp, path)
	if err != nil {
		return nil, err
	}
	info := &pmcorev1alpha1.AccountInfo{}
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountInfoName}, info); err != nil {
		return nil, fmt.Errorf("the AccountInfo of %s: %w", path, err)
	}
	return info, nil
}

// requireAccountGone deletes the Account name in cl's workspace and waits
// until it is gone, looking often: what is checked next has to hold from
// that moment on.
func requireAccountGone(t *testing.T, cl ctrlruntimeclient.Client, name string, timeout time.Duration) {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, ctrlruntimeclient.IgnoreNotFound(cl.Delete(ctx, &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: name}})))
	wait.Eventually(t, func() (bool, string) {
		account := &pmcorev1alpha1.Account{}
		err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, account)
		if err == nil {
			return false, fmt.Sprintf("finalizers %v:\n%s", account.Finalizers, wait.Conditions(account.Status.Conditions))
		}
		return apierrors.IsNotFound(err), err.Error()
	}, timeout, handoverTick, "account %s should be gone", name)
}
