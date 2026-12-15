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
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/keycloak"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
)

// TestOwnerLogsIn: the owner of an organization logs in, with whatever
// identity provider the installation has, and kcp takes the token and lets
// them list the accounts of the organization. A user with no role in it is
// kept out.
//
// With Keycloak the owner is the user Platform Mesh creates in the realm of
// the organization, given a password here. With Dex, which has static users
// only, owner and stranger are two of them (DEX_USERS, DEX_PASSWORD; set by
// contrib/tilt/env.sh): one issuer for all organizations, so the stranger
// logs in too, and only their roles keep them out.
func TestOwnerLogsIn(t *testing.T) {
	const account = "team-a"
	inst := pm.Env(t)
	features := pm.Require(t, inst, pm.WithOpenFGA)
	if !features.Has(pm.WithKeycloak) && !features.Has(pm.WithDex) {
		t.Skipf("needs %s or %s to log in with; the installation has %s", pm.WithKeycloak, pm.WithDex, features)
	}
	ctx := t.Context()
	kcp, err := inst.KCP(ctx)
	require.NoError(t, err)

	// Runs share the cluster: each gets an organization of its own.
	id := rand.String(8)
	org := "e2e-login-" + id
	owner, stranger, password := loginUsers(t, features, id)
	t.Logf("organization %s, owner %s, stranger %s", org, owner, stranger)

	orgs := tenant.Client(t, kcp, tenant.OrgsPath)
	t.Cleanup(func() {
		// The context of the test is done by now. The organization is
		// only asked to go.
		err := orgs.Delete(context.Background(), &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: org}})
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting organization %s: %v", org, err)
		}
	})

	tenant.EnsureOrganization(t, kcp, org, owner)
	tenant.EnsureAccount(t, kcp, org, account, owner)
	if features.Has(pm.WithKeycloak) {
		// The owner Platform Mesh created has to set a password on the
		// first login; EnsureUser does that for them.
		kc, err := inst.Keycloak(ctx)
		require.NoError(t, err)
		_, err = kc.EnsureUser(ctx, org, keycloak.User{Email: owner, FirstName: "Owner", LastName: "User", Password: password})
		require.NoError(t, err)
	}

	// The owner, logged in, sees the account. kcp may take a moment to
	// trust the issuer of a new organization.
	wait.Eventually(t, func() (bool, string) {
		token, err := tenant.Authenticate(ctx, inst, org, owner, password)
		if err != nil {
			return false, err.Error()
		}
		cl, err := tenant.NewClient(tenant.WithToken(kcp, token), tenant.OrganizationPath(org))
		if err != nil {
			return false, err.Error()
		}
		list := &pmcorev1alpha1.AccountList{}
		if err := cl.List(ctx, list); err != nil {
			return false, fmt.Sprintf("listing the accounts as %s: %v", owner, err)
		}
		if len(list.Items) != 1 || list.Items[0].Name != account {
			return false, fmt.Sprintf("%s sees %d accounts, not %s", owner, len(list.Items), account)
		}
		return true, ""
	}, 2*time.Minute, 2*time.Second, "%s logs in to %s and lists its accounts", owner, org)

	// The stranger has no role in the organization.
	err = tenant.Client(t, tenant.As(kcp, stranger), tenant.OrganizationPath(org)).List(ctx, &pmcorev1alpha1.AccountList{})
	require.True(t, apierrors.IsForbidden(err), "%s, who has no role, should be forbidden, got: %v", stranger, err)
	if features.Has(pm.WithDex) {
		// One issuer for all organizations: the token of the stranger is
		// good, and still the request is forbidden.
		token, err := tenant.Authenticate(ctx, inst, org, stranger, password)
		require.NoError(t, err)
		err = tenant.Client(t, tenant.WithToken(kcp, token), tenant.OrganizationPath(org)).List(ctx, &pmcorev1alpha1.AccountList{})
		require.True(t, apierrors.IsForbidden(err), "%s, logged in without a role, should be forbidden, got: %v", stranger, err)
	}
}

// loginUsers are the owner and the stranger of TestOwnerLogsIn, and the
// password of the owner.
func loginUsers(t *testing.T, features pm.Features, id string) (owner, stranger, password string) {
	t.Helper()
	if features.Has(pm.WithKeycloak) {
		return fmt.Sprintf("owner-%s@example.com", id), fmt.Sprintf("stranger-%s@example.com", id), "MyPass1234"
	}
	users := strings.Split(os.Getenv("DEX_USERS"), ",")
	password = os.Getenv("DEX_PASSWORD")
	require.True(t, len(users) >= 2 && users[0] != "" && users[1] != "" && password != "",
		"DEX_USERS needs two static users of Dex, DEX_PASSWORD their password (contrib/tilt/env.sh sets them)")
	return users[0], users[1], password
}
