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

package bootstrap_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	accountoperator "go.platform-mesh.io/apis/static-assets/components/account-operator"
	extensionmanageroperator "go.platform-mesh.io/apis/static-assets/components/extension-manager-operator"
	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	"go.platform-mesh.io/apis/static-assets/components/portal"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// TestInit installs the platform the way a cluster does: one kcp admin (the
// platform-mesh-operator there) creates the workspaces, applies the wiring
// and hands every component the kubeconfig of its operator identity, admin
// of the component's workspace and of nothing else. With it the components
// install their own objects, as their init containers do.
func TestInit(t *testing.T) {
	instance, err := kcp.ComponentInit(t.Context())
	require.NoError(t, err)
	admin := instance.BaseConfig()
	ctx := t.Context()

	// Keycloak and the terminal are switched off: they do not run.
	enabled := func(component string) bool {
		return component != pmkeycloakoperator.Name && component != terminalcontrollermanager.Name
	}
	initializing := kcpmanifests.Initializing(enabled)
	wiring, err := kcpmanifests.WiringTree(enabled)
	require.NoError(t, err)

	// The admin's first pass creates the workspaces. It cannot finish:
	// the wiring binds exports no component has installed yet.
	_ = pmbootstrap.Install(ctx, admin, wiring, pmbootstrap.InstallOptions{})

	clientFor, err := pmbootstrap.ClientFor(admin)
	require.NoError(t, err)
	root, err := clientFor(pmbootstrap.RootWorkspace)
	require.NoError(t, err)
	system, err := clientFor(pmbootstrap.SystemWorkspace)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		ws := &kcptenancyv1alpha1.Workspace{}
		return root.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "platform-mesh-system"}, ws) == nil && ws.Status.Phase == "Ready"
	}, time.Minute, time.Second)

	// The admin hands out the operator identities; the components run
	// their init, all at once and in no order, as their pods would.
	data := accountoperator.Options{WebhookCA: selfSignedCA(t)}.Data()
	tokens := map[string]string{}
	names := make([]string, 0, len(initializing))
	for _, c := range initializing {
		sa, err := pmbootstrap.GrantOperator(ctx, system, c.Name)
		require.NoError(t, err, c.Name)
		require.Equal(t, c.Name+"-operator", sa)
		tokens[c.Name], err = operatorToken(t, system, c.Name)
		require.NoError(t, err, c.Name)
		names = append(names, c.Name)
	}
	require.ElementsMatch(t, []string{accountoperator.Name, extensionmanageroperator.Name, pmopenfgaoperator.Name}, names,
		"the frontends and the provider-operator have no kcp kubeconfig of their own: the admin applies their objects")
	require.NotContains(t, names, portal.Name)

	var g errgroup.Group
	for _, c := range initializing {
		g.Go(func() error {
			return pmbootstrap.Init(ctx, pmbootstrap.OperatorConfig(admin, tokens[c.Name]), c, pmbootstrap.InstallOptions{Data: data, Retry: retry})
		})
	}
	require.NoError(t, g.Wait())

	// With the exports there, the admin's wiring goes through.
	wiringData := map[string]any{"baseDomainPort": "portal.localhost:8443"}
	require.NoError(t, pmbootstrap.Install(ctx, admin, wiring, pmbootstrap.InstallOptions{Data: wiringData, Retry: retry}))

	for _, name := range []string{accountoperator.Export, extensionmanageroperator.Export, "openfga.platform-mesh.io"} {
		require.NoError(t, system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &kcpapisv1alpha2.APIExport{}), "APIExport %s, installed by its component", name)
	}
	// Installed by the admin: the provider-operator's export, and
	// Keycloak's APIs although Keycloak is off.
	require.NoError(t, system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "providers.platform-mesh.io"}, &kcpapisv1alpha2.APIExport{}))
	require.NoError(t, system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "keycloak.platform-mesh.io"}, &kcpapisv1alpha2.APIExport{}))
	require.True(t, apierrors.IsNotFound(system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "terminal.platform-mesh.io"}, &kcpapisv1alpha2.APIExport{})))

	orgs, err := clientFor("root:orgs")
	require.NoError(t, err)
	binding := &kcpapisv1alpha2.APIBinding{}
	require.Eventually(t, func() bool {
		return orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountoperator.Export}, binding) == nil && binding.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound
	}, time.Minute, time.Second, "the wiring binds the component's export in :root:orgs")

	// The portal's pages came with the wiring, once the
	// extension-manager-operator had installed their API.
	home := &unstructured.Unstructured{}
	home.SetAPIVersion("ui.platform-mesh.io/v1alpha1")
	home.SetKind("ContentConfiguration")
	require.NoError(t, system.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "main-home"}, home))

	org := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, root.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "org"}, org))
	require.Equal(t, []string{"bindings", "openfga"}, extends(t, org))
	// The rules came with the wiring, each for the export of a component.
	for rule, export := range map[string]string{"core": accountoperator.Export, "ui": extensionmanageroperator.Export} {
		exports, _ := ruleExports(t, system, rule)
		require.Equal(t, []string{export}, exports, "APIBindingRule %s", rule)
	}

	// An operator identity is admin of its workspace and of nothing else.
	asAccountOperator, err := pmbootstrap.ClientFor(pmbootstrap.OperatorConfig(admin, tokens[accountoperator.Name]))
	require.NoError(t, err)
	inSystem, err := asAccountOperator(pmbootstrap.SystemWorkspace)
	require.NoError(t, err)
	require.NoError(t, inSystem.List(ctx, &corev1.SecretList{}, ctrlruntimeclient.InNamespace("default")), "its own workspace")
	for _, other := range []string{pmbootstrap.RootWorkspace, "root:orgs"} {
		elsewhere, err := asAccountOperator(other)
		require.NoError(t, err)
		require.Error(t, elsewhere.List(ctx, &corev1.ConfigMapList{}, ctrlruntimeclient.InNamespace("default")), "workspace %s", other)
	}

	// Running the init again changes nothing and does not fail.
	require.NoError(t, pmbootstrap.Init(ctx, pmbootstrap.OperatorConfig(admin, tokens[initializing[0].Name]), initializing[0], pmbootstrap.InstallOptions{Data: data}))
}

// operatorToken requests a token for the operator ServiceAccount of a
// component, as the platform-mesh-operator does for its kubeconfig.
func operatorToken(t *testing.T, ws ctrlruntimeclient.Client, component string) (string, error) {
	t.Helper()
	seconds := int64(time.Hour.Seconds())
	sa := &corev1.ServiceAccount{}
	sa.Namespace, sa.Name = pmbootstrap.OperatorNamespace, pmbootstrap.OperatorServiceAccount(component)
	tr := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &seconds}}
	if err := ws.SubResource("token").Create(t.Context(), sa, tr); err != nil {
		return "", err
	}
	return tr.Status.Token, nil
}
