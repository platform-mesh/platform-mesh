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

package remoteproviders

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/tenant"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

const (
	// remoteNamespace is where the remote-providers-agent-* charts live
	// in the e2e stack: Tenant and the delivered TenantConnection objects
	// live here.
	remoteNamespace = "platform-mesh-system"

	// agentServerURL points provider-operator (running in the same
	// cluster) at the remote-providers-agent-server Service. TLS is
	// disabled in the e2e stack, so this is plain HTTP on the Service port.
	agentServerURL = "http://remote-providers-agent-server.platform-mesh-system.svc:443/"

	// tenantLabel mirrors
	// services/remote-providers-agent-server/pkg/server/handler.go. We
	// duplicate the string to avoid an e2e dependency on server internals.
	tenantLabel = "remote.providers.platform-mesh.io/tenant"

	readinessTimeout = 2 * time.Minute
	workspaceTimeout = 2 * time.Minute
	pollInterval     = 2 * time.Second
)

// TestHandshakeHappyPath exercises the RFC 016 flow end-to-end: a
// Connection in a fresh account workspace points at a Tenant running on
// PM's own runtime cluster, provider-operator completes the
// handshake, and remote-providers-agent-server records the delivered
// kubeconfig as an Active TenantConnection.
func TestHandshakeHappyPath(t *testing.T) {
	ctx := t.Context()
	id := rand.String(8)
	org := "e2e-connection-" + id
	account := "team"
	owner := fmt.Sprintf("owner-%s@example.com", id)
	t.Logf("organization %s, owner %s", org, owner)

	kcp := pm.KCP(t, "")
	kubeCfg := pm.Kube(t)
	kube := remoteProvidersClient(t, kubeCfg)

	// 1. Fresh org + account. The organization goes on cleanup, taking
	// its workspace, the account below it, and anything we created in
	// them with it.
	orgs := tenant.Client(t, kcp, tenant.OrgsPath)
	t.Cleanup(func() {
		ctx := context.Background()
		if err := orgs.Delete(ctx, &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: org}}); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting organization %s: %v", org, err)
		}
	})

	tenant.EnsureOrganization(t, kcp, org, owner)
	wait.WorkspaceReadyWithin(t, orgs, org, workspaceTimeout, time.Second)
	tenant.EnsureAccount(t, kcp, org, account, owner)
	wait.WorkspaceReadyWithin(t, tenant.Client(t, kcp, tenant.OrganizationPath(org)), account, workspaceTimeout, time.Second)

	acctCfg := pm.Workspace(kcp, tenant.AccountPath(org, account))
	acctCl := remoteProvidersClient(t, acctCfg)

	// 2. Bind connections.providers.platform-mesh.io in the account
	// workspace so Connection resources are reachable there, accepting the
	// export's secrets claim so provider-operator can read the token Secret
	// and mint the SA token through the APIExport virtual workspace.
	claim := func(group, resource string) kcpapisv1alpha2.AcceptablePermissionClaim {
		return kcpapisv1alpha2.AcceptablePermissionClaim{
			ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{
				PermissionClaim: kcpapisv1alpha2.PermissionClaim{GroupResource: kcpapisv1alpha2.GroupResource{Group: group, Resource: resource}, Verbs: []string{"*"}},
				Selector:        kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true},
			},
			State: kcpapisv1alpha2.ClaimAccepted,
		}
	}
	binding := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "connections.providers.platform-mesh.io"},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{
					Path: "root:platform-mesh-system",
					Name: "connections.providers.platform-mesh.io",
				},
			},
			PermissionClaims: []kcpapisv1alpha2.AcceptablePermissionClaim{
				claim("", "secrets"),
			},
		},
	}
	require.NoError(t, acctCl.Create(ctx, binding))
	wait.APIBindingBound(t, acctCl, binding.Name)

	// 3. Namespace + ServiceAccount in the account workspace, with a
	// Role granting self-TokenRequest so the remote providers agent's
	// renewal loop can keep the delivered kubeconfig fresh.
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "connection-" + id}}
	require.NoError(t, acctCl.Create(ctx, ns))

	saName := "delivery"
	require.NoError(t, acctCl.Create(ctx, &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{Name: saName, Namespace: ns.Name},
	}))
	require.NoError(t, acctCl.Create(ctx, &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: "renew-self", Namespace: ns.Name},
		Rules: []rbacv1.PolicyRule{{
			APIGroups:     []string{""},
			Resources:     []string{"serviceaccounts/token"},
			ResourceNames: []string{saName},
			Verbs:         []string{"create"},
		}},
	}))
	require.NoError(t, acctCl.Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "renew-self", Namespace: ns.Name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: saName, Namespace: ns.Name}},
		RoleRef:    rbacv1.RoleRef{Kind: "Role", Name: "renew-self", APIGroup: "rbac.authorization.k8s.io"},
	}))

	// 4. Tenant on the runtime cluster. remote-providers-agent-operator
	// mints a `<name>-registration-token` Secret with a pmrt1 token we
	// can hand to provider-operator through the Connection.
	tenantName := "e2e-" + id
	tenantObj := &remotev1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{Name: tenantName, Namespace: remoteNamespace},
	}
	require.NoError(t, kube.Create(ctx, tenantObj))
	t.Cleanup(func() {
		if err := kube.Delete(context.Background(), tenantObj); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("deleting Tenant %s: %v", tenantName, err)
		}
	})

	tokenValue := waitForRegistrationToken(t, kube, tenantName)

	// 5. Mirror the registration token into a Secret in the SA namespace,
	// as Connection.spec.registrationTokenSecretRef expects it.
	tokenSecretName := "remote-token"
	require.NoError(t, acctCl.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: tokenSecretName, Namespace: ns.Name},
		Data:       map[string][]byte{remotev1alpha1.RegistrationTokenSecretKey: []byte(tokenValue)},
	}))

	// 6. Connection drives the handshake. provider-operator picks it up
	// through the connections.providers.platform-mesh.io APIExportEndpointSlice in
	// root:platform-mesh-system.
	conn := &pmprovidersv1alpha1.Connection{
		ObjectMeta: metav1.ObjectMeta{Name: "to-remote", Namespace: ns.Name},
		Spec: pmprovidersv1alpha1.ConnectionSpec{
			ServiceAccountRef: corev1.LocalObjectReference{Name: saName},
			URL:               agentServerURL,
			RegistrationTokenSecretRef: pmprovidersv1alpha1.RegistrationTokenSecretRef{
				Name: tokenSecretName,
				Key:  remotev1alpha1.RegistrationTokenSecretKey,
			},
		},
	}
	require.NoError(t, acctCl.Create(ctx, conn))

	// 7. KubeconfigDelivered=True / HandshakeSucceeded is the terminal
	// happy-path signal on the PM side.
	wait.Eventually(t, func() (bool, string) {
		cur := &pmprovidersv1alpha1.Connection{}
		if err := acctCl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: conn.Name, Namespace: conn.Namespace}, cur); err != nil {
			return false, err.Error()
		}
		cond := meta.FindStatusCondition(cur.Status.Conditions, pmprovidersv1alpha1.ConnectionConditionKubeconfigDelivered)
		if cond == nil {
			return false, "KubeconfigDelivered condition not set yet"
		}
		if cond.Status != metav1.ConditionTrue || cond.Reason != pmprovidersv1alpha1.ConnectionHandshakeSucceededReason {
			return false, fmt.Sprintf("KubeconfigDelivered=%s reason=%s: %s", cond.Status, cond.Reason, cond.Message)
		}
		return true, ""
	}, readinessTimeout, pollInterval, "Connection should reach HandshakeSucceeded")

	// 8. Remote side records exactly one Active TenantConnection tagged
	// with the Tenant, carrying the kubeconfig the server stored.
	var delivered remotev1alpha1.TenantConnection
	wait.Eventually(t, func() (bool, string) {
		var list remotev1alpha1.TenantConnectionList
		if err := kube.List(ctx, &list,
			ctrlruntimeclient.InNamespace(remoteNamespace),
			ctrlruntimeclient.MatchingLabels{tenantLabel: tenantName}); err != nil {
			return false, err.Error()
		}
		if len(list.Items) != 1 {
			return false, fmt.Sprintf("want 1 TenantConnection, got %d", len(list.Items))
		}
		tc := list.Items[0]
		if tc.Status.Phase != remotev1alpha1.TenantConnectionPhaseActive {
			return false, fmt.Sprintf("TenantConnection phase=%q", tc.Status.Phase)
		}
		if tc.Spec.KubeconfigSecretRef == nil {
			return false, "TenantConnection has no kubeconfigSecretRef"
		}
		delivered = tc
		return true, ""
	}, readinessTimeout, pollInterval, "remote-providers-agent-server should record an Active TenantConnection")

	// The delivered kubeconfig Secret exists and is non-empty.
	kcSecret := &corev1.Secret{}
	require.NoError(t, kube.Get(ctx, ctrlruntimeclient.ObjectKey{
		Name: delivered.Spec.KubeconfigSecretRef.Name, Namespace: remoteNamespace,
	}, kcSecret))
	require.NotEmpty(t, kcSecret.Data["kubeconfig"], "delivered kubeconfig Secret is empty")

	// 9. Deleting the Connection removes the delivered kubeconfig on the
	// remote side: provider-operator's finalizer sends DELETE, the server
	// deletes the Secret, and the operator deletes the TenantConnection.
	require.NoError(t, acctCl.Delete(ctx, conn))
	wait.Eventually(t, func() (bool, string) {
		err := kube.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(&delivered), &remotev1alpha1.TenantConnection{})
		if apierrors.IsNotFound(err) {
			return true, ""
		}
		return false, fmt.Sprintf("TenantConnection still present (err=%v)", err)
	}, readinessTimeout, pollInterval, "TenantConnection should be removed after the Connection is deleted")
	wait.Eventually(t, func() (bool, string) {
		err := acctCl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(conn), &pmprovidersv1alpha1.Connection{})
		if apierrors.IsNotFound(err) {
			return true, ""
		}
		return false, fmt.Sprintf("Connection still present (err=%v)", err)
	}, readinessTimeout, pollInterval, "Connection finalizer should be released")
}

// remoteProvidersClient builds a controller-runtime client over the
// framework scheme extended with the providers and remote.providers
// types. pm.NewClient's shared scheme doesn't carry those groups.
func remoteProvidersClient(t testing.TB, cfg *rest.Config) ctrlruntimeclient.Client {
	t.Helper()
	s := scheme.New(t,
		pmcorev1alpha1.AddToScheme,
		pmprovidersv1alpha1.AddToScheme,
		remotev1alpha1.AddToScheme,
	)
	cfg = rest.CopyConfig(cfg)
	if cfg.Timeout == 0 {
		cfg.Timeout = time.Minute
	}
	if cfg.WarningHandler == nil && cfg.WarningHandlerWithContext == nil {
		cfg.WarningHandlerWithContext = rest.NoWarnings{}
	}
	cl, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: s})
	require.NoError(t, err)
	return cl
}

// waitForRegistrationToken polls for the `<tenant>-registration-token`
// Secret the remote-providers-agent-operator mints when a Tenant becomes
// ready, and returns the pmrt1 token string it contains.
func waitForRegistrationToken(t testing.TB, cl ctrlruntimeclient.Client, tenantName string) string {
	t.Helper()
	var token string
	wait.Eventually(t, func() (bool, string) {
		sec := &corev1.Secret{}
		err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{
			Name: tenantName + "-registration-token", Namespace: remoteNamespace,
		}, sec)
		if err != nil {
			return false, err.Error()
		}
		raw, ok := sec.Data[remotev1alpha1.RegistrationTokenSecretKey]
		if !ok || len(raw) == 0 {
			return false, "registrationToken key not populated yet"
		}
		token = string(raw)
		return true, ""
	}, readinessTimeout, pollInterval, "remote-providers-agent-operator should mint the registration-token Secret")
	return token
}
