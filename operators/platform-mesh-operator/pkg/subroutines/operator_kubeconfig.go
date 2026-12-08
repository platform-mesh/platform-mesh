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
	"context"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh-operator/internal/config"

	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// OperatorKubeconfigSecret returns the name of the Secret with the kcp
// kubeconfig of a component: "<component>-kubeconfig", the Secret the
// component's chart mounts.
func OperatorKubeconfigSecret(component string) string {
	return component + "-kubeconfig"
}

// ensureOperatorKubeconfigs gives every component of components its
// operator identity (pmbootstrap.GrantOperator): a ServiceAccount
// "<component>-operator" that is admin of the component's workspace,
// root:platform-mesh-system, and of nothing else. Its kubeconfig goes into
// the Secret OperatorKubeconfigSecret(component): the component installs its
// own objects with it (its init container) and then runs with it. The
// platform-mesh-operator stays the only holder of kcp admin.
func ensureOperatorKubeconfigs(
	ctx context.Context,
	k8sClient ctrlruntimeclient.Client,
	kcpHelper KcpHelper,
	cfg *rest.Config,
	operatorCfg *config.OperatorConfig,
	inst *pmcorev1alpha1.PlatformMesh,
	components []pmbootstrap.Component,
) error {
	log := logger.LoadLoggerFromContext(ctx)
	workspace, err := kcpHelper.NewKcpClient(rest.CopyConfig(cfg), pmbootstrap.SystemWorkspace)
	if err != nil {
		return errors.Wrap(err, "kcp client for %s", pmbootstrap.SystemWorkspace)
	}
	hostURL, err := createScopedKubeconfigURLForAPIExportName(*operatorCfg, inst, pmbootstrap.SystemWorkspace, false)
	if err != nil {
		return err
	}
	caData := cfg.CAData
	if caData == nil {
		caData = []byte{}
	}
	caData = AppendRootShardCAPEMIfMissing(ctx, k8sClient, operatorCfg, caData)

	for _, c := range components {
		saName, err := pmbootstrap.GrantOperator(ctx, workspace, c.Name)
		if err != nil {
			return errors.Wrap(err, "operator identity of %s", c.Name)
		}
		secret := OperatorKubeconfigSecret(c.Name)
		if err := writeScopedTokenSecret(ctx, k8sClient, workspace, secret, operatorCfg.KCP.Namespace, saName, hostURL, caData); err != nil {
			return errors.Wrap(err, "kubeconfig of %s", c.Name)
		}
		log.Debug().Str("component", c.Name).Str("secret", secret).Msg("Ensured operator kubeconfig")
	}
	return nil
}

// componentKubeconfigSecrets returns the names of the Secrets
// ensureOperatorKubeconfigs writes for inst when the components run their
// init, so that nothing else writes them.
func componentKubeconfigSecrets(inst *pmcorev1alpha1.PlatformMesh, operatorCfg *config.OperatorConfig) map[string]bool {
	out := map[string]bool{}
	if !operatorCfg.Subroutines.KcpSetup.ComponentsInit {
		return out
	}
	for _, c := range initializingComponents(inst) {
		out[OperatorKubeconfigSecret(c.Name)] = true
	}
	return out
}

// writtenByKcpSetup says whether the Secret of pc is one of owned, the
// Secrets componentKubeconfigSecrets returns. KcpSetup writes those into
// operatorCfg.KCP.Namespace only: a connection with the same Secret name in
// another namespace is not one of them.
func writtenByKcpSetup(owned map[string]bool, operatorCfg *config.OperatorConfig, pc pmcorev1alpha1.ProviderConnection) bool {
	return owned[pc.Secret] && ptr.Deref(pc.Namespace, operatorCfg.KCP.Namespace) == operatorCfg.KCP.Namespace
}
