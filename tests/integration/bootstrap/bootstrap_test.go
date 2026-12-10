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

// Package bootstrap_test installs Platform Mesh into a kcp the way a
// component bootstrapping itself does: with golang-commons/bootstrap, from the
// manifests the components ship.
package bootstrap_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	accountoperator "go.platform-mesh.io/apis/static-assets/components/account-operator"
	pmauthenticationoperator "go.platform-mesh.io/apis/static-assets/components/pm-authentication-operator"
	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const retry = 3 * time.Minute

// selfSignedCA returns a PEM CA certificate: kcp refuses a webhook whose CA
// bundle is not one.
func selfSignedCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "bootstrap-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func refs(t *testing.T, wst *kcptenancyv1alpha1.WorkspaceType) (extends, bindings []string) {
	t.Helper()
	if wst.Spec.Extend.With != nil {
		for _, ref := range wst.Spec.Extend.With {
			extends = append(extends, string(ref.Name))
		}
	}
	for _, ref := range wst.Spec.DefaultAPIBindings {
		bindings = append(bindings, ref.Export)
	}
	return extends, bindings
}

// TestInstall installs the platform with its mandatory components in one
// go, then lets two optional components install themselves, and checks that
// neither undoes what the other added to the WorkspaceTypes.
func TestInstall(t *testing.T) {
	instance, err := kcp.Bootstrap(t.Context())
	require.NoError(t, err)
	cfg := instance.BaseConfig()

	tree, err := kcpmanifests.Tree(func(component string) bool {
		switch component {
		case pmauthenticationoperator.Name, pmkeycloakoperator.Name, pmopenfgaoperator.Name, terminalcontrollermanager.Name:
			return false
		}
		return true
	})
	require.NoError(t, err)

	ca := selfSignedCA(t)
	data := accountoperator.Options{WebhookURL: "https://127.0.0.1:9443", WebhookCA: ca}.Data()
	data["baseDomainPort"] = "portal.localhost:8443"
	require.NoError(t, pmbootstrap.Install(t.Context(), cfg, tree, pmbootstrap.InstallOptions{Data: data, Retry: retry}))

	clientFor, err := pmbootstrap.ClientFor(cfg)
	require.NoError(t, err)
	root, err := clientFor(pmbootstrap.RootWorkspace)
	require.NoError(t, err)
	system, err := clientFor(pmbootstrap.SystemWorkspace)
	require.NoError(t, err)

	for _, name := range []string{"platform-mesh-system", "orgs", "providers"} {
		ws := &kcptenancyv1alpha1.Workspace{}
		require.NoError(t, root.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, ws), "workspace %s", name)
		require.Equal(t, kcpcorev1alpha1.LogicalClusterPhaseReady, ws.Status.Phase, "workspace %s", name)
	}

	binding := &kcpapisv1alpha2.APIBinding{}
	require.NoError(t, system.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: accountoperator.Export}, binding))
	require.Equal(t, kcpapisv1alpha2.APIBindingPhaseBound, binding.Status.Phase)

	webhook := &admissionregistrationv1.MutatingWebhookConfiguration{}
	require.NoError(t, system.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "account-operator.webhooks.core.platform-mesh.io"}, webhook))
	require.Equal(t, "https://127.0.0.1:9443/mutate-core-platform-mesh-io-v1alpha1-account", *webhook.Webhooks[0].ClientConfig.URL)
	require.Equal(t, ca, webhook.Webhooks[0].ClientConfig.CABundle)

	// The portal's pages, through the ui.platform-mesh.io binding the
	// extension-manager-operator brings.
	home := &unstructured.Unstructured{}
	home.SetAPIVersion("ui.platform-mesh.io/v1alpha1")
	home.SetKind("ContentConfiguration")
	require.NoError(t, system.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "main-home"}, home))

	org := &kcptenancyv1alpha1.WorkspaceType{}
	require.NoError(t, root.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "org"}, org))
	extends, bindings := refs(t, org)
	require.Empty(t, extends, "no optional component, so organizations wait for no operator")
	require.NotContains(t, bindings, "terminal.platform-mesh.io")

	// A second pass changes nothing and does not fail.
	require.NoError(t, pmbootstrap.Install(t.Context(), cfg, tree, pmbootstrap.InstallOptions{Data: data}))

	// Two components install themselves, one after the other.
	require.NoError(t, pmbootstrap.InstallComponent(t.Context(), cfg, terminalcontrollermanager.Component, pmbootstrap.InstallOptions{Retry: retry}))
	require.NoError(t, pmbootstrap.InstallComponent(t.Context(), cfg, pmopenfgaoperator.Component, pmbootstrap.InstallOptions{Retry: retry}))

	export := &kcpapisv1alpha2.APIExport{}
	require.NoError(t, system.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "terminal.platform-mesh.io"}, export))
	require.NoError(t, system.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "openfga.platform-mesh.io"}, export))

	require.NoError(t, root.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "org"}, org))
	extends, bindings = refs(t, org)
	require.Equal(t, []string{"openfga"}, extends)
	require.Contains(t, bindings, "terminal.platform-mesh.io", "what the terminal added survives OpenFGA installing itself")
	require.Contains(t, bindings, accountoperator.Export, "what the platform set survives")

	// Installing a component again adds nothing twice.
	require.NoError(t, pmbootstrap.InstallComponent(t.Context(), cfg, terminalcontrollermanager.Component, pmbootstrap.InstallOptions{Retry: retry}))
	require.NoError(t, root.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "org"}, org))
	_, again := refs(t, org)
	require.Equal(t, bindings, again)
}
