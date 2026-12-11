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

// Package sharedissuer holds black-box e2e scenarios of a Platform Mesh whose
// organizations share one OIDC issuer (spec.authentication.oidc) instead of
// having a Keycloak realm each. They run against the Tilt environment started
// with --with=dex (`task tilt:e2e:dex`), and skip everywhere else.
package sharedissuer

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// The static users of Dex and the organizations they are members of, as
// contrib/tilt/lib/settings.Tiltfile sets them up: a user is a member of an
// organization by the group "org:<organization>" in their token. Dex has no
// API to add users or groups, so every run works with the same ones.
const (
	orgAlpha = "alpha"
	orgBeta  = "beta"

	// userAlpha is a member of orgAlpha only, userBeta of orgBeta only and
	// userBoth of both.
	userAlpha = "dev@portal.localhost"
	userBeta  = "viewer@portal.localhost"
	userBoth  = "admin@portal.localhost"

	password = "password"

	// authTimeout is how long kcp may take to pick up the authentication
	// configuration of a new organization.
	authTimeout = 2 * time.Minute
	tick        = 2 * time.Second
)

// TestOrganizationsAreSeparatedByGroup: all organizations trust the same
// issuer, so the token of any of its users is valid everywhere. What keeps a
// user out of an organization is the group of the organization, which the
// token has to carry: kcp does not authenticate it there otherwise. The same
// group is needed to create the organization, or its creator could not enter
// it. :root:orgs, where organizations are listed and created, takes every
// user of the issuer.
func TestOrganizationsAreSeparatedByGroup(t *testing.T) {
	if !pm.HasDex() {
		t.Skip("DEX_ISSUER_URL is not set: the Platform Mesh has no issuer its organizations share (task tilt:e2e:dex)")
	}
	ctx := t.Context()
	kcp := pm.KCP(t, "")
	dex := pm.Dex(t)

	login := func(email string, scopes ...string) *rest.Config {
		token, err := dex.Login(ctx, email, password, scopes...)
		require.NoError(t, err)
		return tenant.WithToken(kcp, token)
	}
	alphaUser, betaUser, bothUser := login(userAlpha), login(userBeta), login(userBoth)
	// The same user, logged in without asking for their groups.
	noGroups := login(userAlpha, "openid", "email")

	// The users are static and so are the organizations they are members of:
	// every run works with the same two. They are left in place and found
	// again by the next run, which then skips nothing but their creation.
	adminOrgs := tenant.Client(t, kcp, tenant.OrgsPath)

	// Every user of the issuer gets into :root:orgs, with or without groups.
	for name, user := range map[string]*rest.Config{userAlpha: alphaUser, userBeta: betaUser, userBoth: bothUser, userAlpha + " without groups": noGroups} {
		err := tenant.Client(t, user, tenant.OrgsPath).List(ctx, &pmcorev1alpha1.AccountList{})
		require.NoError(t, err, "%s should be able to list the organizations", name)
	}

	// Nobody creates an organization they would not get into. The check
	// comes before the one for an organization that exists already.
	err := createOrganization(ctx, alphaUser, orgBeta)
	require.True(t, apierrors.IsForbidden(err), "%s should not create %s, got: %v", userAlpha, orgBeta, err)
	require.ErrorContains(t, err, `"org:`+orgBeta+`"`, "the refusal should name the missing group")
	err = createOrganization(ctx, noGroups, orgAlpha)
	require.True(t, apierrors.IsForbidden(err), "%s without groups should not create %s, got: %v", userAlpha, orgAlpha, err)

	// Members do.
	for org, creator := range map[string]*rest.Config{orgAlpha: alphaUser, orgBeta: betaUser} {
		err := createOrganization(ctx, creator, org)
		require.True(t, err == nil || apierrors.IsAlreadyExists(err), "creating organization %s: %v", org, err)
	}
	for org, creator := range map[string]string{orgAlpha: userAlpha, orgBeta: userBeta} {
		wait.WorkspaceReadyWithin(t, adminOrgs, org, tenant.OrganizationTimeout, time.Second)
		account := tenant.RequireOrganization(t, kcp, org)
		require.NotNil(t, account.Spec.Creator)
		require.Equal(t, creator, *account.Spec.Creator, "the creator of %s", org)
	}

	// The creator of an organization gets into it and is its owner. kcp
	// learns about the organization's authentication a moment after it is
	// there; until then it turns everybody away.
	for org, creator := range map[string]*rest.Config{orgAlpha: alphaUser, orgBeta: betaUser} {
		wait.Eventually(t, func() (bool, string) {
			if err := listIn(ctx, creator, org); err != nil {
				return false, err.Error()
			}
			return true, ""
		}, authTimeout, tick, "the creator of %s should get into it", org)
	}

	// From here on kcp authenticates in both organizations, and a refusal
	// is about the token.
	for _, tc := range []struct {
		name string
		user *rest.Config
		org  string
	}{
		{userAlpha, alphaUser, orgBeta},
		{userBeta, betaUser, orgAlpha},
		{userAlpha + " without groups", noGroups, orgAlpha},
		{userAlpha + " without groups", noGroups, orgBeta},
	} {
		err := listIn(ctx, tc.user, tc.org)
		require.True(t, apierrors.IsUnauthorized(err), "kcp should not authenticate %s in %s, got: %v", tc.name, tc.org, err)
	}

	// A member who did not create the organization is authenticated; what
	// they may do there is a matter of their roles, of which they have none.
	for _, org := range []string{orgAlpha, orgBeta} {
		err := listIn(ctx, bothUser, org)
		require.False(t, apierrors.IsUnauthorized(err), "kcp should authenticate %s in %s, got: %v", userBoth, org, err)
	}

	// Nobody gets further up.
	err = tenant.Client(t, alphaUser, "root").List(ctx, &pmcorev1alpha1.AccountList{})
	require.True(t, apierrors.IsUnauthorized(err), "kcp should not authenticate %s in :root, got: %v", userAlpha, err)
}

// createOrganization creates the organization name as the user of the config.
func createOrganization(ctx context.Context, user *rest.Config, name string) error {
	orgs, err := tenant.NewClient(user, tenant.OrgsPath)
	if err != nil {
		return err
	}
	return orgs.Create(ctx, &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg, DisplayName: name},
	})
}

// listIn reads the workspace of the organization org as the user of the
// config: its AccountInfo, which an owner may read.
func listIn(ctx context.Context, user *rest.Config, org string) error {
	cl, err := tenant.NewClient(user, tenant.OrganizationPath(org))
	if err != nil {
		return err
	}
	return cl.List(ctx, &pmcorev1alpha1.AccountInfoList{}, ctrlruntimeclient.Limit(1))
}
