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
	"bytes"
	"context"
	"fmt"
	"time"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"

	"github.com/kcp-dev/logicalcluster/v3"
	mcclient "github.com/kcp-dev/multicluster-provider/client"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const (
	// rootCAConfigMapName is published by kcp in every namespace of a workspace.
	rootCAConfigMapName = "kube-root-ca.crt"

	defaultKubeconfigSecretNamespace = "default"
	defaultKubeconfigSecretKey       = "kubeconfig"

	// providerTokenKey holds the plain token next to the kubeconfig, see tokenSecretKey.
	providerTokenKey = "token"
	// tokenIssuedAtAnnotation and tokenExpiresAtAnnotation on the kubeconfig Secret
	// record the granted lifetime of its token.
	tokenIssuedAtAnnotation  = "providers.platform-mesh.io/token-issued-at"
	tokenExpiresAtAnnotation = "providers.platform-mesh.io/token-expires-at"
)

// kubeconfigSecretTarget is where the kubeconfig of provider is written, in the
// user's workspace.
func kubeconfigSecretTarget(provider *pmprovidersv1alpha1.Provider) (name, namespace, key string) {
	if s := provider.Spec.ProviderKubeconfigSecret; s != nil {
		return s.Name, s.Namespace, s.Key
	}
	return provider.Name + "-provider-kubeconfig", defaultKubeconfigSecretNamespace, defaultKubeconfigSecretKey
}

// tokenSecretKey is the Secret key of the plain token. The kubeconfig refers to it
// as its tokenFile, so it must not collide with the kubeconfig key.
func tokenSecretKey(kubeconfigKey string) string {
	if kubeconfigKey == providerTokenKey {
		return providerTokenKey + "-file"
	}
	return providerTokenKey
}

// tokenMinter requests a token for a ServiceAccount.
type tokenMinter func(ctx context.Context, cl ctrlruntimeclient.Client, sa *corev1.ServiceAccount, expiration time.Duration) (*authenticationv1.TokenRequest, error)

func mintToken(ctx context.Context, cl ctrlruntimeclient.Client, sa *corev1.ServiceAccount, expiration time.Duration) (*authenticationv1.TokenRequest, error) {
	seconds := int64(expiration.Seconds())
	tr := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &seconds}}
	if err := cl.SubResource("token").Create(ctx, sa, tr); err != nil {
		return nil, err
	}
	return tr, nil
}

// tokenRefreshTime is when a token is renewed: after two thirds of the lifetime it
// was granted, which kcp may have shortened.
func tokenRefreshTime(issuedAt, expiresAt time.Time) time.Time {
	return issuedAt.Add(expiresAt.Sub(issuedAt) * 2 / 3)
}

// kubeconfigReconciler writes a kubeconfig for the provider workspace into a Secret in
// the user's workspace. The kubeconfig authenticates as the provider's
// ServiceAccount; its token is renewed after two thirds of its lifetime. On deletion
// the Secret is deleted.
//
// It works in two workspaces:
//   - Provider's workspace (root:providers:<provider>): uses `kcpAdminClient` to manage the provider's ServiceAccount token;
//   - User's workspace (root:orgs:<Org>:<Account>): uses `cl` to manage the kubeconfig Secret.
type kubeconfigReconciler struct {
	kcpAdminClient  mcclient.ClusterClient
	providersWsPath logicalcluster.Path
	frontProxyURL   string

	tokenExpiration time.Duration
	mintToken       tokenMinter
	now             func() time.Time
}

func (r *kubeconfigReconciler) reconcile(ctx context.Context, cl ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (result, error) {
	if !provider.DeletionTimestamp.IsZero() {
		if err := deleteKubeconfigSecret(ctx, cl, provider.Status.ProviderKubeconfigSecretRef); err != nil {
			r.setFailed(provider, err)
			return result{}, err
		}
		provider.Status.ProviderKubeconfigSecretRef = nil
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderDeletingReason, "Kubeconfig Secret deleted")
		return result{}, nil
	}

	res, err := r.ensure(ctx, cl, provider)
	if err != nil {
		r.setFailed(provider, err)
	}
	return res, err
}

func (r *kubeconfigReconciler) ensure(ctx context.Context, cl ctrlruntimeclient.Client, provider *pmprovidersv1alpha1.Provider) (result, error) {
	log := ctrllog.FromContext(ctx)

	secretName, secretNamespace, kubeconfigKey := kubeconfigSecretTarget(provider)

	// spec.providerKubeconfigSecret moved the Secret: remove the old one.
	if ref := provider.Status.ProviderKubeconfigSecretRef; ref != nil && (ref.Name != secretName || ref.Namespace != secretNamespace) {
		if err := deleteKubeconfigSecret(ctx, cl, ref); err != nil {
			return result{}, err
		}
		provider.Status.ProviderKubeconfigSecretRef = nil
	}

	clusterName, _ := mccontext.ClusterFrom(ctx)
	// Provider workspace, through kcpAdminClient: its URL and CA.
	wsName := providerWorkspaceName(string(clusterName), provider)
	wsPath := r.providersWsPath.Join(wsName)
	ws := &kcptenancyv1alpha1.Workspace{}
	if err := r.kcpAdminClient.Cluster(r.providersWsPath).Get(ctx, ctrlruntimeclient.ObjectKey{Name: wsName}, ws); err != nil {
		return result{}, fmt.Errorf("get workspace %s: %w", wsPath, err)
	}
	if ws.Spec.Cluster == "" {
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderKubeconfigPendingReason, fmt.Sprintf("Waiting for workspace %s to be scheduled", wsPath))
		return result{stop: true, requeueAfter: pollInterval}, nil
	}

	rootCA := &corev1.ConfigMap{}
	if err := r.kcpAdminClient.Cluster(wsPath).Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: providerSANamespace, Name: rootCAConfigMapName}, rootCA); ctrlruntimeclient.IgnoreNotFound(err) != nil {
		return result{}, fmt.Errorf("get ConfigMap %s/%s in %s: %w", providerSANamespace, rootCAConfigMapName, wsPath, err)
	}
	caData := []byte(rootCA.Data["ca.crt"])
	if len(caData) == 0 {
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderKubeconfigPendingReason, fmt.Sprintf("Waiting for kcp to publish the root CA in %s", wsPath))
		return result{stop: true, requeueAfter: pollInterval}, nil
	}

	server := provider.Spec.HostOverride
	if server == "" {
		server = r.frontProxyURL
	}
	server += logicalcluster.Name(ws.Spec.Cluster).Path().RequestPath()

	// User's workspace, through cl: is the current token still good?
	provider.Status.ProviderKubeconfigSecretRef = &corev1.SecretReference{Name: secretName, Namespace: secretNamespace}
	secret, err := getKubeconfigSecret(ctx, cl, secretNamespace, secretName)
	if err != nil {
		return result{}, err
	}

	now := r.now()
	if issuedAt, expiresAt, ok := validToken(secret, kubeconfigKey, server, caData); ok {
		if refreshAt := tokenRefreshTime(issuedAt, expiresAt); now.Before(refreshAt) {
			r.setIssued(provider, secretNamespace, secretName, expiresAt)
			return result{requeueAfter: refreshAt.Sub(now)}, nil
		}
	}

	tr, err := r.issueToken(ctx, wsPath, provider)
	if err != nil {
		return result{}, err
	}
	expiresAt := tr.Status.ExpirationTimestamp.Time

	tokenKey := tokenSecretKey(kubeconfigKey)
	kubeconfig, err := clientcmd.Write(newKubeconfig(server, caData, tr.Status.Token, tokenKey))
	if err != nil {
		return result{}, fmt.Errorf("serialize kubeconfig: %w", err)
	}
	data := map[string][]byte{
		kubeconfigKey: kubeconfig,
		tokenKey:      []byte(tr.Status.Token),
	}
	if err := writeKubeconfigSecret(ctx, cl, secret, data, now, expiresAt); err != nil {
		return result{}, err
	}

	log.Info("Issued provider kubeconfig", "secret", secretNamespace+"/"+secretName, "expiresAt", expiresAt)
	r.setIssued(provider, secretNamespace, secretName, expiresAt)

	return result{requeueAfter: max(tokenRefreshTime(now, expiresAt).Sub(now), pollInterval)}, nil
}

// Provider workspace, through kcpAdminClient.

// issueToken requests a token for the provider's ServiceAccount in the provider
// workspace at path.
func (r *kubeconfigReconciler) issueToken(ctx context.Context, path logicalcluster.Path, provider *pmprovidersv1alpha1.Provider) (*authenticationv1.TokenRequest, error) {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: providerServiceAccountName(provider), Namespace: providerSANamespace}}
	tr, err := r.mintToken(ctx, r.kcpAdminClient.Cluster(path), sa, r.tokenExpiration)
	if err != nil {
		return nil, fmt.Errorf("request token for ServiceAccount %s/%s in %s: %w", sa.Namespace, sa.Name, path, err)
	}
	return tr, nil
}

// User's workspace, through the APIExport virtual workspace.

// getKubeconfigSecret returns the kubeconfig Secret, or an empty Secret with its name
// if it does not exist yet.
func getKubeconfigSecret(ctx context.Context, cl ctrlruntimeclient.Client, namespace, name string) (*corev1.Secret, error) {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(secret), secret); ctrlruntimeclient.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("get Secret %s/%s: %w", namespace, name, err)
	}
	return secret, nil
}

// writeKubeconfigSecret writes data into secret and records the lifetime of its
// token. It creates the Namespace of secret if needed.
func writeKubeconfigSecret(ctx context.Context, cl ctrlruntimeclient.Client, secret *corev1.Secret, data map[string][]byte, issuedAt, expiresAt time.Time) error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: secret.Namespace}}
	if err := cl.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("ensure Namespace %s: %w", secret.Namespace, err)
	}

	if _, err := controllerutil.CreateOrUpdate(ctx, cl, secret, func() error {
		secret.Data = data
		if secret.Annotations == nil {
			secret.Annotations = map[string]string{}
		}
		secret.Annotations[tokenIssuedAtAnnotation] = issuedAt.UTC().Format(time.RFC3339)
		secret.Annotations[tokenExpiresAtAnnotation] = expiresAt.UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		return fmt.Errorf("write Secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}
	return nil
}

// deleteKubeconfigSecret deletes the Secret ref points at, if any.
func deleteKubeconfigSecret(ctx context.Context, cl ctrlruntimeclient.Client, ref *corev1.SecretReference) error {
	if ref == nil {
		return nil
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: ref.Name, Namespace: ref.Namespace}}
	if err := ctrlruntimeclient.IgnoreNotFound(cl.Delete(ctx, secret)); err != nil {
		return fmt.Errorf("delete Secret %s/%s: %w", ref.Namespace, ref.Name, err)
	}
	return nil
}

func (r *kubeconfigReconciler) setIssued(provider *pmprovidersv1alpha1.Provider, namespace, name string, expiresAt time.Time) {
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionTrue,
		pmprovidersv1alpha1.ProviderKubeconfigIssuedReason,
		fmt.Sprintf("Secret %s/%s holds a token valid until %s", namespace, name, expiresAt.UTC().Format(time.RFC3339)))
}

func (r *kubeconfigReconciler) setFailed(provider *pmprovidersv1alpha1.Provider, err error) {
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse,
		pmprovidersv1alpha1.ProviderKubeconfigFailedReason, err.Error())
}

// validToken returns when the token in secret was issued and when it expires, if
// secret holds a kubeconfig with a token for server and caData. Anything else needs a
// new kubeconfig.
func validToken(secret *corev1.Secret, kubeconfigKey, server string, caData []byte) (issuedAt, expiresAt time.Time, ok bool) {
	issuedAt, issuedErr := time.Parse(time.RFC3339, secret.Annotations[tokenIssuedAtAnnotation])
	expiresAt, expiresErr := time.Parse(time.RFC3339, secret.Annotations[tokenExpiresAtAnnotation])
	if issuedErr != nil || expiresErr != nil || len(secret.Data[tokenSecretKey(kubeconfigKey)]) == 0 {
		return time.Time{}, time.Time{}, false
	}
	kubeconfig, err := clientcmd.Load(secret.Data[kubeconfigKey])
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	kubeContext, ok := kubeconfig.Contexts[kubeconfig.CurrentContext]
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	cluster, ok := kubeconfig.Clusters[kubeContext.Cluster]
	if !ok || cluster.Server != server || !bytes.Equal(cluster.CertificateAuthorityData, caData) {
		return time.Time{}, time.Time{}, false
	}
	return issuedAt, expiresAt, true
}

// newKubeconfig sets both token and tokenFile: client-go re-reads tokenFile (relative
// to the kubeconfig, i.e. the mounted Secret) and uses token when the file is missing.
func newKubeconfig(server string, caData []byte, token, tokenFile string) clientcmdapi.Config {
	return clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"default-cluster": {Server: server, CertificateAuthorityData: caData}},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"default-auth": {Token: token, TokenFile: tokenFile}},
		Contexts:       map[string]*clientcmdapi.Context{"default-context": {Cluster: "default-cluster", AuthInfo: "default-auth"}},
		CurrentContext: "default-context",
	}
}
