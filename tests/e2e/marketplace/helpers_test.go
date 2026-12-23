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

package marketplace

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmmarketplacev1alpha1 "go.platform-mesh.io/apis/marketplace/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/keycloak"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	exportsPath     = "root:platform-mesh-system"
	policiesExport  = "administration.marketplace.platform-mesh.io"
	tenancyExport   = "tenancy.marketplace.platform-mesh.io"
	providersExport = "providers.marketplace.platform-mesh.io"

	providersPath = "root:providers"

	password = "MyPass1234"
	tick     = 2 * time.Second
)

type workspace struct {
	path    string
	cluster string
}

func createProviderWorkspace(t *testing.T, kcp *rest.Config, name string) workspace {
	t.Helper()
	providers := tenant.Client(t, kcp, providersPath)
	ws := &kcptenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       kcptenancyv1alpha1.WorkspaceSpec{Type: &kcptenancyv1alpha1.WorkspaceTypeReference{Name: "provider", Path: "root"}},
	}
	require.NoError(t, providers.Create(t.Context(), ws), "creating workspace %s in %s", name, providersPath)
	t.Cleanup(func() {
		err := providers.Delete(context.Background(), ws)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting workspace %s in %s: %v", name, providersPath, err)
		}
	})
	wait.WorkspaceReadyWithin(t, providers, name, 2*time.Minute, tick)
	require.NoError(t, providers.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, ws), "reading workspace %s in %s", name, providersPath)
	require.NotEmpty(t, ws.Spec.Cluster, "workspace %s in %s is Ready and must name its logical cluster", name, providersPath)
	return workspace{path: providersPath + ":" + name, cluster: ws.Spec.Cluster}
}

func createExport(t *testing.T, kcp *rest.Config, path, name string) {
	t.Helper()
	export := &kcpapisv1alpha2.APIExport{ObjectMeta: metav1.ObjectMeta{Name: name}}
	require.NoError(t, tenant.Client(t, kcp, path).Create(t.Context(), export), "creating APIExport %s in %s", name, path)
}

// bindProvidersExport lets the marketplace write RBAC in the provider workspace.
func bindProvidersExport(t *testing.T, kcp *rest.Config, path string) {
	t.Helper()
	verbs := []string{"get", "list", "watch", "create", "update", "delete"}
	bindExport(t, kcp, path, providersExport,
		accepted("rbac.authorization.k8s.io", "clusterroles", verbs...),
		accepted("rbac.authorization.k8s.io", "clusterrolebindings", verbs...),
	)
}

// bindTenancyExport lets the marketplace read the workspace path and ID.
func bindTenancyExport(t *testing.T, kcp *rest.Config, path string) {
	t.Helper()
	bindExport(t, kcp, path, tenancyExport, accepted("core.kcp.io", "logicalclusters", "get", "list", "watch"))
}

// bindPoliciesExport makes the Policy kind available in the workspace.
func bindPoliciesExport(t *testing.T, kcp *rest.Config, path string) {
	t.Helper()
	bindExport(t, kcp, path, policiesExport)
}

func bindExport(t *testing.T, kcp *rest.Config, path, export string, claims ...kcpapisv1alpha2.AcceptablePermissionClaim) {
	t.Helper()
	cl := tenant.Client(t, kcp, path)
	binding := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: export},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference:        kcpapisv1alpha2.BindingReference{Export: &kcpapisv1alpha2.ExportBindingReference{Path: exportsPath, Name: export}},
			PermissionClaims: claims,
		},
	}
	require.NoError(t, cl.Create(t.Context(), binding), "binding %s of %s in %s", export, exportsPath, path)
	wait.APIBindingBound(t, cl, export)
}

func accepted(group, resource string, verbs ...string) kcpapisv1alpha2.AcceptablePermissionClaim {
	return kcpapisv1alpha2.AcceptablePermissionClaim{
		ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{
			PermissionClaim: kcpapisv1alpha2.PermissionClaim{GroupResource: kcpapisv1alpha2.GroupResource{Group: group, Resource: resource}, Verbs: verbs},
			Selector:        kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true},
		},
		State: kcpapisv1alpha2.ClaimAccepted,
	}
}

func createOrganization(t *testing.T, kcp *rest.Config, name, owner string) {
	t.Helper()
	orgs := tenant.Client(t, kcp, tenant.OrgsPath)
	t.Cleanup(func() {
		err := orgs.Delete(context.Background(), &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: name}})
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting organization %s: %v", name, err)
		}
	})
	tenant.EnsureOrganization(t, kcp, name, owner)
	_, err := pm.Keycloak(t).EnsureUser(t.Context(), name, keycloak.User{Email: owner, FirstName: "Owner", LastName: "User", Password: password})
	require.NoError(t, err, "giving %s a password in the realm of organization %s", owner, name)
}

func createAccount(t *testing.T, kcp *rest.Config, parent, name, owner string) {
	t.Helper()
	wait.For(t, tenant.AccountTimeout, tick, "account "+name+" in "+parent+" should be Ready", func() (*pmcorev1alpha1.Account, error) {
		account, err := tenant.ApplyAccountIn(t.Context(), kcp, parent, name, owner)
		if apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("%w: %w", tenant.ErrNotReady, err)
		}
		return account, err
	})
	wait.WorkspaceReadyWithin(t, tenant.Client(t, kcp, parent), name, time.Minute, tick)
}

func createPolicy(t *testing.T, kcp *rest.Config, path, name string, spec pmmarketplacev1alpha1.PolicySpec) {
	t.Helper()
	cl := tenant.Client(t, kcp, path)
	wait.Eventually(t, func() (bool, string) {
		err := cl.Create(t.Context(), &pmmarketplacev1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return false, err.Error()
		}
		return true, ""
	}, time.Minute, tick, "policy %s should be created in %s once the workspace serves %s", name, path, policiesExport)
}

func waitReady(t *testing.T, kcp *rest.Config, path, name string) metav1.Condition {
	t.Helper()
	cl := tenant.Client(t, kcp, path)
	policy := wait.For(t, time.Minute, tick, "policy "+name+" in "+path+" should be Ready", func() (*pmmarketplacev1alpha1.Policy, error) {
		policy := &pmmarketplacev1alpha1.Policy{}
		if err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, policy); err != nil {
			return nil, err
		}
		return policy, wait.CheckReadyAt(policy.Status.Conditions, policy.Generation)
	})
	return *meta.FindStatusCondition(policy.Status.Conditions, "Ready")
}

func deletePolicy(t *testing.T, kcp *rest.Config, path, name string) {
	t.Helper()
	policy := &pmmarketplacev1alpha1.Policy{ObjectMeta: metav1.ObjectMeta{Name: name}}
	require.NoError(t, tenant.Client(t, kcp, path).Delete(t.Context(), policy), "deleting policy %s in %s", name, path)
}

func logIn(t *testing.T, kcp *rest.Config, org, email string) *rest.Config {
	t.Helper()
	token, err := tenant.Login(t.Context(), kcp, pm.Keycloak(t), org, email, password)
	require.NoError(t, err, "logging %s in to the realm of organization %s", email, org)
	return tenant.WithToken(kcp, token)
}

func bindWithin(t *testing.T, timeout time.Duration, user *rest.Config, path, exportPath, export string) error {
	t.Helper()
	cl, err := tenant.NewClient(user, path)
	if err != nil {
		return err
	}
	binding := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: export},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{Export: &kcpapisv1alpha2.ExportBindingReference{Path: exportPath, Name: export}},
		},
	}
	deadline := time.Now().Add(timeout)
	for {
		err := cl.Create(t.Context(), binding)
		if !apierrors.IsForbidden(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-t.Context().Done():
			return t.Context().Err()
		case <-time.After(tick):
		}
	}
}

// bindUntilRefused attempts to bind as a dry run. Admitted bindings leave no objects behind.
func bindUntilRefused(t *testing.T, timeout time.Duration, user *rest.Config, path, exportPath, export string) error {
	t.Helper()
	cl, err := tenant.NewClient(user, path)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	for {
		binding := &kcpapisv1alpha2.APIBinding{
			ObjectMeta: metav1.ObjectMeta{GenerateName: export + "-"},
			Spec: kcpapisv1alpha2.APIBindingSpec{
				Reference: kcpapisv1alpha2.BindingReference{Export: &kcpapisv1alpha2.ExportBindingReference{Path: exportPath, Name: export}},
			},
		}
		err := cl.Create(t.Context(), binding, ctrlruntimeclient.DryRunAll)
		if apierrors.IsForbidden(err) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-t.Context().Done():
			return t.Context().Err()
		case <-time.After(tick):
		}
	}
}
