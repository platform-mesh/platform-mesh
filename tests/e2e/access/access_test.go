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

// Package access holds the e2e test of the access virtual workspace: the
// list of accounts a user can access, asked the way the portal asks for it
// when the list view of a content configuration sets accessReview, through
// the GraphQL gateway as the logged-in user.
package access

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/gateway"
	"go.platform-mesh.io/platform-mesh/tests/framework/iam"
	"go.platform-mesh.io/platform-mesh/tests/framework/keycloak"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
)

const (
	password = "MyPass1234"

	// How long a change of a role takes to show in the review: the
	// virtual workspace asks OpenFGA on every review, so only the write
	// of the tuples is waited for.
	reviewTimeout = 2 * time.Minute
	tick          = 2 * time.Second
)

// TestAccessibleAccounts: in an organization with the accounts team-a,
// team-b and team-a:sub, the access review lists every account to the
// owner of the organization, only team-a to a member of team-a, and nothing
// to a guest without a role. Ownership is inherited downward in the
// authorization model, membership is not: an owner of team-a also gets
// team-a:sub. Taking the role from the member takes team-a from their list.
//
// The review is addressed to a workspace; every workspace of the
// organization gives the same answer, which is checked from the
// organization and from team-b, which the member cannot access.
func TestAccessibleAccounts(t *testing.T) {
	ctx := t.Context()
	inst := pm.Env(t)
	kcp := pm.KCP(t, "")
	kc := pm.Keycloak(t)

	// Runs share the cluster: each gets an organization and users of its own.
	id := rand.String(8)
	org := "e2e-access-" + id
	owner := fmt.Sprintf("owner-%s@example.com", id)
	member := fmt.Sprintf("member-%s@example.com", id)
	guest := fmt.Sprintf("guest-%s@example.com", id)
	t.Logf("organization %s, owner %s, member %s, guest %s", org, owner, member, guest)

	orgs := tenant.Client(t, kcp, tenant.OrgsPath)
	t.Cleanup(func() {
		// The context of the test is done by now. The organization is
		// only asked to go; its realm, with the users, goes with it.
		ctx := context.Background()
		err := orgs.Delete(ctx, &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: org}})
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting organization %s: %v", org, err)
		}
	})

	// The organization, its accounts and its users.
	tenant.EnsureOrganization(t, kcp, org, owner)
	orgPath := tenant.OrganizationPath(org)
	teamA := tenant.AccountPath(org, "team-a")
	teamB := tenant.AccountPath(org, "team-b")
	sub := teamA + ":sub"
	tenant.EnsureAccount(t, kcp, org, "team-a", owner)
	tenant.EnsureAccount(t, kcp, org, "team-b", owner)
	wait.For(t, tenant.AccountTimeout, tick, "account sub in "+teamA+" should be Ready", func() (*pmcorev1alpha1.Account, error) {
		account, err := tenant.ApplyAccountIn(ctx, kcp, teamA, "sub", owner)
		// Right after team-a the authorization webhook may not know it
		// yet: see tenant.EnsureAccount.
		if apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("%w: %w", tenant.ErrNotReady, err)
		}
		return account, err
	})
	tenant.EnsureInvite(t, kcp, org, "member", member)
	tenant.EnsureInvite(t, kcp, org, "guest", guest)
	for _, email := range []string{owner, member, guest} {
		_, err := kc.EnsureUser(ctx, org, keycloak.User{Email: email, FirstName: "E2E", LastName: "User", Password: password})
		require.NoError(t, err)
	}
	ownerToken := login(t, kc, org, owner)
	memberToken := login(t, kc, org, member)
	guestToken := login(t, kc, org, guest)

	// The owner sees every account, ready.
	accessible(t, inst, org, orgPath, ownerToken, owner, teamA, sub, teamB)
	accounts, err := gateway.AccessibleAccounts(ctx, inst, org, orgPath, ownerToken)
	require.NoError(t, err)
	for _, account := range accounts {
		if strings.HasPrefix(account.Path, orgPath+":") {
			require.True(t, account.Ready, "account %s should be ready", account.Path)
			require.Equal(t, account.Path[strings.LastIndex(account.Path, ":")+1:], account.Name)
		}
	}

	// Before any role, the member and the guest see nothing.
	accessible(t, inst, org, orgPath, memberToken, member)
	accessible(t, inst, org, orgPath, guestToken, guest)

	// A member of team-a sees team-a: not team-b, and not team-a:sub,
	// since membership is not inherited. The answer is the same
	// whichever workspace of the organization the review is addressed to,
	// also one the member cannot access.
	require.NoError(t, iam.Grant(ctx, inst, org, "team-a", ownerToken, member, iam.RoleMember))
	accessible(t, inst, org, orgPath, memberToken, member, teamA)
	accessible(t, inst, org, teamB, memberToken, member, teamA)
	accessible(t, inst, org, orgPath, guestToken, guest)

	// An owner of team-a sees team-a and what is below it.
	require.NoError(t, iam.Grant(ctx, inst, org, "team-a", ownerToken, guest, iam.RoleOwner))
	accessible(t, inst, org, orgPath, guestToken, guest, teamA, sub)

	// Taking the role takes the account from the list.
	require.NoError(t, iam.Revoke(ctx, inst, org, "team-a", ownerToken, member, iam.RoleMember))
	accessible(t, inst, org, orgPath, memberToken, member)

	// The token of an organization is taken only for a review addressed
	// to a workspace of that organization: the front-proxy uses the
	// authenticators of the organization only there.
	_, err = gateway.AccessibleAccounts(ctx, inst, org, "root", ownerToken)
	require.ErrorContains(t, err, "Unauthorized", "a review addressed to root should not take the token of the organization")
}

// login logs the user in to the realm of the organization and returns their
// ID token, what the portal sends.
func login(t *testing.T, kc keycloak.Client, org, email string) string {
	t.Helper()
	return wait.For(t, time.Minute, tick, email+" should be able to log in", func() (string, error) {
		token, err := tenant.Login(t.Context(), pm.KCP(t, ""), kc, org, email, password)
		if err != nil {
			return "", fmt.Errorf("%w: %w", wait.ErrNotReady, err)
		}
		return token, nil
	})
}

// accessible waits until the review, addressed to the workspace at
// workspace as the user with the token, lists exactly the accounts at the
// paths want of the organization. Accounts outside the organization, like
// the organization itself, are not compared.
func accessible(t *testing.T, inst pm.Installation, org, workspace, token, who string, want ...string) {
	t.Helper()
	orgPath := tenant.OrganizationPath(org)
	slices.Sort(want)
	if want == nil {
		want = []string{}
	}
	wait.Eventually(t, func() (bool, string) {
		accounts, err := gateway.AccessibleAccounts(t.Context(), inst, org, workspace, token)
		if err != nil {
			return false, err.Error()
		}
		got := []string{}
		for _, account := range accounts {
			if strings.HasPrefix(account.Path, orgPath+":") {
				got = append(got, account.Path)
			}
		}
		if !slices.Equal(got, want) {
			return false, fmt.Sprintf("got %v", got)
		}
		return true, ""
	}, reviewTimeout, tick, "%s should access exactly %v (review in %s)", who, want, workspace)
}
