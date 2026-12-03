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

package provider

import (
	"context"
	"fmt"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kcp-dev/logicalcluster/v3"
	mcclient "github.com/kcp-dev/multicluster-provider/client"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
)

// providerSANamespace holds the provider's ServiceAccount in the provider workspace.
const providerSANamespace = "default"

func providerServiceAccountName(provider *pmprovidersv1alpha1.Provider) string {
	return provider.Name + "-provider"
}

func providerClusterRoleBindingName(provider *pmprovidersv1alpha1.Provider) string {
	return provider.Name + "-provider"
}

// legacyTokenSecretName is the Secret in which older versions stored a token that
// never expires.
func legacyTokenSecretName(provider *pmprovidersv1alpha1.Provider) string {
	return provider.Name + "-provider-token"
}

// serviceAccountReconciler ensures the provider's ServiceAccount in the provider
// workspace and binds it to cluster-admin there. On deletion it does nothing: the
// workspace takes its content with it.
type serviceAccountReconciler struct {
	kcpAdminClient  mcclient.ClusterClient
	providersWsPath logicalcluster.Path
}

func (r *serviceAccountReconciler) reconcile(ctx context.Context, _ ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (result, error) {
	if !provider.DeletionTimestamp.IsZero() {
		return result{}, nil
	}

	if err := r.ensure(ctx, provider); err != nil {
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderKubeconfigFailedReason, err.Error())
		return result{}, err
	}
	return result{}, nil
}

func (r *serviceAccountReconciler) ensure(ctx context.Context, provider *pmprovidersv1alpha1.Provider) error {
	clusterName, _ := mccontext.ClusterFrom(ctx)
	path := r.providersWsPath.Join(providerWorkspaceName(string(clusterName), provider))
	cl := r.kcpAdminClient.Cluster(path)

	saName := providerServiceAccountName(provider)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: providerSANamespace}}
	if err := cl.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ensure Namespace %s in %s: %w", providerSANamespace, path, err)
	}

	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: saName, Namespace: providerSANamespace}}
	if err := cl.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ensure ServiceAccount %s/%s in %s: %w", providerSANamespace, saName, path, err)
	}

	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: providerClusterRoleBindingName(provider)}}
	if _, err := controllerutil.CreateOrUpdate(ctx, cl, crb, func() error {
		crb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"}
		crb.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: providerSANamespace, Name: saName}}
		return nil
	}); err != nil {
		return fmt.Errorf("ensure ClusterRoleBinding %s in %s: %w", crb.Name, path, err)
	}

	// Deleting the legacy token Secret revokes its token.
	legacy := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: legacyTokenSecretName(provider), Namespace: providerSANamespace}}
	if err := ctrlruntimeclient.IgnoreNotFound(cl.Delete(ctx, legacy)); err != nil {
		return fmt.Errorf("delete legacy token Secret %s/%s in %s: %w", legacy.Namespace, legacy.Name, path, err)
	}
	return nil
}
