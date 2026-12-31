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

package subroutines

import (
	"testing"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	accountoperator "go.platform-mesh.io/apis/static-assets/components/account-operator"
	extensionmanageroperator "go.platform-mesh.io/apis/static-assets/components/extension-manager-operator"
	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func withToggles(names ...string) *pmcorev1alpha1.PlatformMesh {
	inst := &pmcorev1alpha1.PlatformMesh{}
	for _, n := range names {
		inst.Spec.FeatureToggles = append(inst.Spec.FeatureToggles, pmcorev1alpha1.FeatureToggle{Name: n})
	}
	return inst
}

func TestComponentKubeconfigSecrets(t *testing.T) {
	off := &config.OperatorConfig{}
	require.Empty(t, componentKubeconfigSecrets(withToggles(), off), "without componentsInit ProviderSecret writes every kubeconfig")

	on := &config.OperatorConfig{}
	on.Subroutines.KcpSetup.ComponentsInit = true
	require.Equal(t, map[string]bool{
		OperatorKubeconfigSecret(accountoperator.Name):          true,
		OperatorKubeconfigSecret(extensionmanageroperator.Name): true,
		OperatorKubeconfigSecret(pmkeycloakoperator.Name):       true,
		OperatorKubeconfigSecret(pmopenfgaoperator.Name):        true,
	}, componentKubeconfigSecrets(withToggles(), on))

	kube := withToggles(FeatureDisableKeycloak)
	kube.Spec.Authorization = &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube}
	require.Equal(t, map[string]bool{
		OperatorKubeconfigSecret(accountoperator.Name):          true,
		OperatorKubeconfigSecret(extensionmanageroperator.Name): true,
	}, componentKubeconfigSecrets(kube, on),
		"a switched-off component gets no kubeconfig")
}

func TestWrittenByKcpSetup(t *testing.T) {
	cfg := &config.OperatorConfig{}
	cfg.KCP.Namespace = "platform-mesh-system"
	owned := map[string]bool{"account-operator-kubeconfig": true}

	require.True(t, writtenByKcpSetup(owned, cfg, pmcorev1alpha1.ProviderConnection{Secret: "account-operator-kubeconfig"}))
	require.True(t, writtenByKcpSetup(owned, cfg, pmcorev1alpha1.ProviderConnection{Secret: "account-operator-kubeconfig", Namespace: ptr.To("platform-mesh-system")}))
	require.False(t, writtenByKcpSetup(owned, cfg, pmcorev1alpha1.ProviderConnection{Secret: "account-operator-kubeconfig", Namespace: ptr.To("other")}),
		"KcpSetup writes into the kcp namespace only")
	require.False(t, writtenByKcpSetup(owned, cfg, pmcorev1alpha1.ProviderConnection{Secret: "portal-kubeconfig"}))
}

func TestEnsureOperatorKubeconfigs(t *testing.T) {
	ctx, scheme, kcpClient, kcpHelper := newScopedKubeconfigTestEnv(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).Build()
	operatorCfg := config.OperatorConfig{}
	operatorCfg.KCP.Namespace = scopedTestNamespace
	operatorCfg.KCP.FrontProxyName = "frontproxy"
	operatorCfg.KCP.FrontProxyPort = "6443"
	components := initializingComponents(withToggles(FeatureDisableKeycloak))

	require.NoError(t, ensureOperatorKubeconfigs(ctx, k8sClient, kcpHelper, &rest.Config{}, &operatorCfg, withToggles(FeatureDisableKeycloak), components))
	// Again, as on every reconcile: nothing fails on what exists already.
	require.NoError(t, ensureOperatorKubeconfigs(ctx, k8sClient, kcpHelper, &rest.Config{}, &operatorCfg, withToggles(FeatureDisableKeycloak), components))

	require.NotEmpty(t, components)
	for _, c := range components {
		sa := pmbootstrap.OperatorServiceAccount(c.Name)
		require.NoError(t, kcpClient.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: pmbootstrap.OperatorNamespace, Name: sa}, &corev1.ServiceAccount{}), c.Name)
		crb := &rbacv1.ClusterRoleBinding{}
		require.NoError(t, kcpClient.Get(ctx, ctrlruntimeclient.ObjectKey{Name: sa}, crb), c.Name)
		require.Equal(t, "cluster-admin", crb.RoleRef.Name, "admin of the component's workspace")

		secret := &corev1.Secret{}
		require.NoError(t, k8sClient.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: scopedTestNamespace, Name: OperatorKubeconfigSecret(c.Name)}, secret), c.Name)
		kubeconfig, err := clientcmd.Load(secret.Data[scopedKubeconfigSecretKey])
		require.NoError(t, err)
		for _, cluster := range kubeconfig.Clusters {
			require.Equal(t, "https://frontproxy-front-proxy."+scopedTestNamespace+":6443/clusters/"+pmbootstrap.SystemWorkspace, cluster.Server, c.Name)
		}
		require.Equal(t, "fake-token", string(secret.Data[scopedTokenSecretKey]), c.Name)
	}
}
