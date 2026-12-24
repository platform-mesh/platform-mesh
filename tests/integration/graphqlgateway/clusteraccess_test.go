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

package graphqlgateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	pmgatewayv1alpha1 "go.platform-mesh.io/apis/gateway/v1alpha1"
	gatewayapischema "go.platform-mesh.io/kubernetes-graphql-gateway/apischema"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/controllers/clusteraccess"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/controllers/reconciler"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/options"
	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/pkg/schemahandler"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const clusterAccessNamespace = "test-ns"

var errInjectedSchemaDelete = errors.New("injected schema deletion failure")

type controllableSchemaHandler struct {
	schemahandler.Handler
	failDelete atomic.Bool
}

func (h *controllableSchemaHandler) Delete(ctx context.Context, clusterName string) error {
	if h.failDelete.Load() {
		return errInjectedSchemaDelete
	}
	return h.Handler.Delete(ctx, clusterName)
}

// ClusterAccessControllerTestSuite runs the listener's ClusterAccess controller
// with the single provider against a kcp workspace. The ClusterAccess objects
// point back at the same workspace with its admin credentials, a
// ServiceAccount token or the client certificate.
type ClusterAccessControllerTestSuite struct {
	suite.Suite

	listenerCfg   *listener.Config
	cancel        context.CancelFunc
	client        ctrlruntimeclient.Client
	schemaHandler *controllableSchemaHandler

	// Credentials of the target workspace for creating test secrets
	targetHost       string
	targetCAData     []byte
	targetCertData   []byte
	targetKeyData    []byte
	targetKubeconfig []byte
}

func TestClusterAccessControllerTestSuite(t *testing.T) {
	suite.Run(t, new(ClusterAccessControllerTestSuite))
}

func (suite *ClusterAccessControllerTestSuite) SetupSuite() {
	tg := newTarget(suite.T(), "gql-clusteraccess")

	suite.targetHost = tg.config.Host
	suite.targetCAData = tg.config.CAData
	suite.targetCertData = tg.config.CertData
	suite.targetKeyData = tg.config.KeyData
	suite.targetKubeconfig = tg.kubeconfig
	suite.client = tg.client

	tmpDir := suite.T().TempDir()

	opts := options.NewOptions()
	opts.Common.Kubeconfig = tg.writeKubeconfig(suite.T(), tmpDir)
	opts.Common.Metrics.BindAddress = "0"
	opts.Common.HealthProbeBindAddress = "0"
	opts.SchemasDir = filepath.Join(tmpDir, "schemas")

	completedOpts, err := opts.Complete()
	suite.Require().NoError(err, "failed to complete options")

	listenerConfig, err := listener.NewConfig(completedOpts)
	suite.Require().NoError(err, "failed to create listener config")

	suite.schemaHandler = &controllableSchemaHandler{Handler: listenerConfig.SchemaHandler}

	r, err := clusteraccess.NewClusterAccessReconciler(
		suite.T().Context(),
		listenerConfig.Manager,
		controller.TypedOptions[mcreconcile.Request]{},
		suite.schemaHandler,
	)
	suite.Require().NoError(err, "failed to create clusteraccess reconciler")

	err = r.SetupWithManager(listenerConfig.Manager)
	suite.Require().NoError(err, "failed to setup clusteraccess reconciler with manager")

	suite.listenerCfg = listenerConfig

	ctx, cancel := context.WithCancel(suite.T().Context())
	suite.cancel = cancel

	t := suite.T()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := listenerConfig.Manager.Start(ctx); err != nil {
			t.Logf("multi-cluster manager stopped: %v", err)
		}
	}()
	// Join the manager before the suite's test completes, so its log line
	// cannot land after the test ended.
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Errorf("manager did not stop within 30s")
		}
	})

	// Wait for manager to be ready
	time.Sleep(500 * time.Millisecond)

	// Create test namespace
	suite.createTestNamespace()

	// Create shared CA secret
	suite.createCASecret()
}

func (suite *ClusterAccessControllerTestSuite) TearDownSuite() {
	suite.cancel()
}

// createTestNamespace creates the test namespace for secrets
func (suite *ClusterAccessControllerTestSuite) createTestNamespace() {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: clusterAccessNamespace},
	}
	err := suite.client.Create(context.Background(), ns)
	suite.Require().NoError(err, "failed to create test namespace")
}

// createCASecret creates a secret with the target workspace CA data
func (suite *ClusterAccessControllerTestSuite) createCASecret() {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "ca-secret",
			Namespace: clusterAccessNamespace,
		},
		Data: map[string][]byte{
			"ca.crt": suite.targetCAData,
		},
	}
	err := suite.client.Create(context.Background(), secret)
	suite.Require().NoError(err, "failed to create CA secret")
}

// grantClusterAdminToSA grants cluster-admin role to a ServiceAccount
func (suite *ClusterAccessControllerTestSuite) grantClusterAdminToSA(saName, saNamespace string) {
	binding := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name: saName + "-cluster-admin",
		},
		RoleRef: rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     "cluster-admin",
		},
		Subjects: []rbacv1.Subject{
			{
				Kind:      "ServiceAccount",
				Name:      saName,
				Namespace: saNamespace,
			},
		},
	}
	err := suite.client.Create(context.Background(), binding)
	suite.Require().NoError(err, "failed to create cluster role binding for %s", saName)
}

// waitForSchemaFile waits for a complete schema file and returns its contents.
func (suite *ClusterAccessControllerTestSuite) waitForSchemaFile(name string) []byte {
	schemaFilePath := filepath.Join(suite.listenerCfg.Options.SchemasDir, name)
	var raw []byte
	suite.Eventually(func() bool {
		var err error
		raw, err = os.ReadFile(schemaFilePath)
		return err == nil && json.Valid(raw)
	}, 10*time.Second, 500*time.Millisecond,
		"expected schema file to be generated for %s", name)
	return raw
}

func (suite *ClusterAccessControllerTestSuite) waitForSchemaFileDeleted(name string) {
	schemaFilePath := filepath.Join(suite.listenerCfg.Options.SchemasDir, name)
	suite.Eventually(func() bool {
		_, err := os.Stat(schemaFilePath)
		return os.IsNotExist(err)
	}, 10*time.Second, 250*time.Millisecond,
		"expected schema file to be deleted for %s", name)
}

func (suite *ClusterAccessControllerTestSuite) waitForClusterAccessDeleted(name string) {
	suite.Eventually(func() bool {
		err := suite.client.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: name}, &pmgatewayv1alpha1.ClusterAccess{})
		return apierrors.IsNotFound(err)
	}, 10*time.Second, 250*time.Millisecond,
		"expected ClusterAccess %s to be deleted", name)
}

func (suite *ClusterAccessControllerTestSuite) waitForSchemaCleanupFinalizer(name string) *pmgatewayv1alpha1.ClusterAccess {
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{}
	suite.Eventually(func() bool {
		if err := suite.client.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: name}, clusterAccess); err != nil {
			return false
		}
		return slices.Contains(clusterAccess.Finalizers, clusteraccess.SchemaCleanupFinalizer)
	}, 10*time.Second, 250*time.Millisecond,
		"expected ClusterAccess %s to have schema cleanup finalizer", name)
	return clusterAccess
}

func (suite *ClusterAccessControllerTestSuite) createKubeconfigClusterAccess(name, schemaPath string) *pmgatewayv1alpha1.ClusterAccess {
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name + "-kubeconfig",
			Namespace: clusterAccessNamespace,
		},
		Data: map[string][]byte{
			"kubeconfig": suite.targetKubeconfig,
		},
	}
	err := suite.client.Create(context.Background(), secret)
	suite.Require().NoError(err, "failed to create kubeconfig secret")

	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Path: schemaPath,
			Auth: &pmgatewayv1alpha1.AuthConfig{
				KubeconfigSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      secret.Name,
						Namespace: secret.Namespace,
					},
					Key: "kubeconfig",
				},
			},
		},
	}
	err = suite.client.Create(context.Background(), clusterAccess)
	suite.Require().NoError(err, "failed to create ClusterAccess")

	return clusterAccess
}

// verifySchemaMetadata validates the contents of a schema file
func (suite *ClusterAccessControllerTestSuite) verifySchemaMetadata(
	raw []byte,
	expectedAuthType pmgatewayv1alpha1.AuthenticationType,
) {
	metadata, err := reconciler.ExtractClusterMetadataFromSchema(raw)
	suite.Require().NoError(err, "failed to extract metadata")

	suite.NotEmpty(metadata.Host, "metadata should have host")
	suite.NotNil(metadata.Auth, "metadata should have auth")
	suite.Equal(expectedAuthType, metadata.Auth.Type, "auth type should match")
}

// TestKubeconfigAuth tests ClusterAccess with kubeconfig authentication
func (suite *ClusterAccessControllerTestSuite) TestKubeconfigAuth() {
	// Create secret with kubeconfig
	kubeconfigSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-secret",
			Namespace: clusterAccessNamespace,
		},
		Data: map[string][]byte{
			"kubeconfig": suite.targetKubeconfig,
		},
	}
	err := suite.client.Create(context.Background(), kubeconfigSecret)
	suite.Require().NoError(err, "failed to create kubeconfig secret")

	// Create ClusterAccess with kubeconfig auth
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kubeconfig-test",
		},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host: suite.targetHost,
			Auth: &pmgatewayv1alpha1.AuthConfig{
				KubeconfigSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      "kubeconfig-secret",
						Namespace: clusterAccessNamespace,
					},
					Key: "kubeconfig",
				},
			},
		},
	}
	err = suite.client.Create(context.Background(), clusterAccess)
	suite.Require().NoError(err, "failed to create ClusterAccess")

	// Wait for schema file to be generated
	raw := suite.waitForSchemaFile("single-kubeconfig-test")

	// Verify schema metadata
	suite.verifySchemaMetadata(raw, pmgatewayv1alpha1.AuthTypeKubeconfig)
}

// TestKubeconfigAuthWithoutHost tests ClusterAccess with kubeconfig authentication and no explicit host.
// The host should be derived from the kubeconfig's server URL.
func (suite *ClusterAccessControllerTestSuite) TestKubeconfigAuthWithoutHost() {
	// Create secret with kubeconfig
	kubeconfigSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "kubeconfig-nohost-secret",
			Namespace: clusterAccessNamespace,
		},
		Data: map[string][]byte{
			"kubeconfig": suite.targetKubeconfig,
		},
	}
	err := suite.client.Create(context.Background(), kubeconfigSecret)
	suite.Require().NoError(err, "failed to create kubeconfig secret")

	// Create ClusterAccess without host — should derive it from kubeconfig
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kubeconfig-nohost-test",
		},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Auth: &pmgatewayv1alpha1.AuthConfig{
				KubeconfigSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      "kubeconfig-nohost-secret",
						Namespace: clusterAccessNamespace,
					},
					Key: "kubeconfig",
				},
			},
		},
	}
	err = suite.client.Create(context.Background(), clusterAccess)
	suite.Require().NoError(err, "failed to create ClusterAccess")

	// Wait for schema file to be generated
	raw := suite.waitForSchemaFile("single-kubeconfig-nohost-test")

	// Verify schema metadata — host should have been derived from kubeconfig
	suite.verifySchemaMetadata(raw, pmgatewayv1alpha1.AuthTypeKubeconfig)
}

func (suite *ClusterAccessControllerTestSuite) TestSchemaFilter() {
	kubeconfigSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "schema-filter-kubeconfig-secret",
			Namespace: clusterAccessNamespace,
		},
		Data: map[string][]byte{
			"kubeconfig": suite.targetKubeconfig,
		},
	}
	err := suite.client.Create(context.Background(), kubeconfigSecret)
	suite.Require().NoError(err, "failed to create kubeconfig secret")

	newClusterAccess := func(name string, schemaFilter *pmgatewayv1alpha1.SchemaFilter) *pmgatewayv1alpha1.ClusterAccess {
		return &pmgatewayv1alpha1.ClusterAccess{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: pmgatewayv1alpha1.ClusterAccessSpec{
				Host: suite.targetHost,
				Auth: &pmgatewayv1alpha1.AuthConfig{
					KubeconfigSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
						SecretReference: corev1.SecretReference{
							Name:      kubeconfigSecret.Name,
							Namespace: kubeconfigSecret.Namespace,
						},
						Key: "kubeconfig",
					},
				},
				SchemaFilter: schemaFilter,
			},
		}
	}

	unfiltered := newClusterAccess("schema-unfiltered-test", nil)
	err = suite.client.Create(context.Background(), unfiltered)
	suite.Require().NoError(err, "failed to create unfiltered ClusterAccess")

	filtered := newClusterAccess("schema-filtered-test", &pmgatewayv1alpha1.SchemaFilter{
		Include: []pmgatewayv1alpha1.ResourceSelector{{
			Group: "", Version: "v1", Resource: "namespaces",
		}},
	})
	err = suite.client.Create(context.Background(), filtered)
	suite.Require().NoError(err, "failed to create filtered ClusterAccess")

	unfilteredRoots := suite.resourceRoots(suite.waitForSchemaFile("single-schema-unfiltered-test"))
	filteredRoots := suite.resourceRoots(suite.waitForSchemaFile("single-schema-filtered-test"))

	suite.Contains(filteredRoots, "/v1, Kind=Namespace")
	// A kcp workspace serves no Pods; ConfigMaps stand in as the excluded
	// core resource the envtest suite checked with Pods.
	suite.Contains(unfilteredRoots, "/v1, Kind=ConfigMap")
	suite.NotContains(filteredRoots, "/v1, Kind=ConfigMap")
	suite.NotContains(filteredRoots, "/v1, Kind=Pod")
	suite.Greater(len(unfilteredRoots), len(filteredRoots))
}

func (suite *ClusterAccessControllerTestSuite) resourceRoots(raw []byte) []string {
	var schemaJSON spec3.OpenAPI
	err := json.Unmarshal(raw, &schemaJSON)
	suite.Require().NoError(err)
	suite.Require().NotNil(schemaJSON.Components)

	var roots []string
	for _, definition := range schemaJSON.Components.Schemas {
		gvk, err := gatewayapischema.ExtractGVK(definition)
		suite.Require().NoError(err)
		if gvk != nil {
			roots = append(roots, gvk.String())
		}
	}
	return roots
}

// TestTokenAuth tests ClusterAccess with token authentication
func (suite *ClusterAccessControllerTestSuite) TestTokenAuth() {
	// First create a ServiceAccount to generate a token
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "token-test-sa",
			Namespace: clusterAccessNamespace,
		},
	}
	err := suite.client.Create(context.Background(), sa)
	suite.Require().NoError(err, "failed to create service account")

	// Grant cluster-admin role to the ServiceAccount for API discovery
	suite.grantClusterAdminToSA("token-test-sa", clusterAccessNamespace)

	// Generate a token using TokenRequest API
	tokenRequest := &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{
			ExpirationSeconds: ptr.To[int64](3600),
		},
	}

	err = suite.client.SubResource("token").Create(context.Background(), sa, tokenRequest)
	suite.Require().NoError(err, "failed to create token request")

	token := tokenRequest.Status.Token
	suite.Require().NotEmpty(token, "token should not be empty")

	// Create secret with the generated token
	tokenSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "token-secret",
			Namespace: clusterAccessNamespace,
		},
		Data: map[string][]byte{
			corev1.ServiceAccountTokenKey: []byte(token),
		},
	}
	err = suite.client.Create(context.Background(), tokenSecret)
	suite.Require().NoError(err, "failed to create token secret")

	// Create ClusterAccess with token auth
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{
			Name: "token-test",
		},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host: suite.targetHost,
			CA: &pmgatewayv1alpha1.CAConfig{
				SecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      "ca-secret",
						Namespace: clusterAccessNamespace,
					},
					Key: "ca.crt",
				},
			},
			Auth: &pmgatewayv1alpha1.AuthConfig{
				TokenSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      "token-secret",
						Namespace: clusterAccessNamespace,
					},
					Key: corev1.ServiceAccountTokenKey,
				},
			},
		},
	}
	err = suite.client.Create(context.Background(), clusterAccess)
	suite.Require().NoError(err, "failed to create ClusterAccess")

	// Wait for schema file to be generated
	raw := suite.waitForSchemaFile("single-token-test")

	// Verify schema metadata
	suite.verifySchemaMetadata(raw, pmgatewayv1alpha1.AuthTypeToken)
}

// createTokenSecret creates a ServiceAccount with cluster-admin and a secret
// holding a token for it.
func (suite *ClusterAccessControllerTestSuite) createTokenSecret(saName, secretName string) {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: saName, Namespace: clusterAccessNamespace}}
	suite.Require().NoError(suite.client.Create(context.Background(), sa), "failed to create service account")
	suite.grantClusterAdminToSA(saName, clusterAccessNamespace)

	tokenRequest := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: ptr.To[int64](3600)}}
	suite.Require().NoError(suite.client.SubResource("token").Create(context.Background(), sa, tokenRequest), "failed to create token request")
	suite.Require().NotEmpty(tokenRequest.Status.Token)

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: clusterAccessNamespace},
		Data:       map[string][]byte{corev1.ServiceAccountTokenKey: []byte(tokenRequest.Status.Token)},
	}
	suite.Require().NoError(suite.client.Create(context.Background(), secret), "failed to create token secret")
}

func (suite *ClusterAccessControllerTestSuite) tokenClusterAccess(name, host, secretName string) *pmgatewayv1alpha1.ClusterAccess {
	return &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host: host,
			Auth: &pmgatewayv1alpha1.AuthConfig{TokenSecretRef: &pmgatewayv1alpha1.SecretKeyRef{
				SecretReference: corev1.SecretReference{Name: secretName, Namespace: clusterAccessNamespace},
				Key:             corev1.ServiceAccountTokenKey,
			}},
		},
	}
}

// TestTokenAuthWithoutCAOnListenerServer: a ClusterAccess without spec.ca
// for the server the listener itself talks to is verified with the
// listener's CA, and that CA is passed to the gateway.
func (suite *ClusterAccessControllerTestSuite) TestTokenAuthWithoutCAOnListenerServer() {
	suite.createTokenSecret("tls-fallback-sa", "tls-fallback-token")
	suite.Require().NoError(suite.client.Create(context.Background(),
		suite.tokenClusterAccess("tls-fallback-test", suite.targetHost, "tls-fallback-token")))

	raw := suite.waitForSchemaFile("single-tls-fallback-test")
	metadata, err := reconciler.ExtractClusterMetadataFromSchema(raw)
	suite.Require().NoError(err)
	suite.Require().NotNil(metadata.InsecureSkipTLSVerify, "metadata must carry an explicit TLS policy")
	suite.False(*metadata.InsecureSkipTLSVerify)
	suite.Require().NotNil(metadata.CA, "the listener's CA must be passed on")

	gatewayCfg, err := pmgatewayv1alpha1.BuildRestConfigFromMetadata(*metadata)
	suite.Require().NoError(err)
	suite.False(gatewayCfg.Insecure, "the gateway must verify the server certificate")
	suite.Equal(suite.targetCAData, gatewayCfg.CAData)
}

// TestTokenAuthWithoutCAOnOtherServer: without spec.ca, a host that is not
// the listener's own server is verified against the system roots, which do
// not trust kcp's CA, so the ClusterAccess fails instead of connecting
// unverified.
func (suite *ClusterAccessControllerTestSuite) TestTokenAuthWithoutCAOnOtherServer() {
	u, err := url.Parse(suite.targetHost)
	suite.Require().NoError(err)
	// The same kcp under another name: not "the same server" for the fallback.
	switch u.Hostname() {
	case "localhost":
		u.Host = strings.Replace(u.Host, "localhost", "127.0.0.1", 1)
	default:
		u.Host = strings.Replace(u.Host, u.Hostname(), "localhost", 1)
	}

	suite.createTokenSecret("tls-remote-sa", "tls-remote-token")
	suite.Require().NoError(suite.client.Create(context.Background(),
		suite.tokenClusterAccess("tls-remote-test", u.String(), "tls-remote-token")))

	suite.Eventually(func() bool {
		ca := &pmgatewayv1alpha1.ClusterAccess{}
		if err := suite.client.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "tls-remote-test"}, ca); err != nil {
			return false
		}
		cond := meta.FindStatusCondition(ca.Status.Conditions, clusteraccess.ConditionTypeReady)
		return cond != nil && cond.Status == metav1.ConditionFalse && strings.Contains(cond.Message, "certificate")
	}, 20*time.Second, 500*time.Millisecond, "expected Ready=False with a certificate error")

	_, err = os.Stat(filepath.Join(suite.listenerCfg.Options.SchemasDir, "single-tls-remote-test"))
	suite.True(os.IsNotExist(err), "no schema may be generated for an unverified server")
}

// TestClientCertAuth tests ClusterAccess with client certificate authentication
func (suite *ClusterAccessControllerTestSuite) TestClientCertAuth() {
	// Create TLS secret with client cert and key
	clientCertSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "client-cert-secret",
			Namespace: clusterAccessNamespace,
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       suite.targetCertData,
			corev1.TLSPrivateKeyKey: suite.targetKeyData,
		},
	}
	err := suite.client.Create(context.Background(), clientCertSecret)
	suite.Require().NoError(err, "failed to create client cert secret")

	// Create ClusterAccess with client cert auth
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{
			Name: "clientcert-test",
		},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host: suite.targetHost,
			CA: &pmgatewayv1alpha1.CAConfig{
				SecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      "ca-secret",
						Namespace: clusterAccessNamespace,
					},
					Key: "ca.crt",
				},
			},
			Auth: &pmgatewayv1alpha1.AuthConfig{
				ClientCertificateRef: &corev1.SecretReference{
					Name:      "client-cert-secret",
					Namespace: clusterAccessNamespace,
				},
			},
		},
	}
	err = suite.client.Create(context.Background(), clusterAccess)
	suite.Require().NoError(err, "failed to create ClusterAccess")

	// Wait for schema file to be generated
	raw := suite.waitForSchemaFile("single-clientcert-test")

	// Verify schema metadata
	suite.verifySchemaMetadata(raw, pmgatewayv1alpha1.AuthTypeClientCert)
}

// TestServiceAccountAuth tests ClusterAccess with service account authentication
func (suite *ClusterAccessControllerTestSuite) TestServiceAccountAuth() {
	// Create a ServiceAccount
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-sa",
			Namespace: clusterAccessNamespace,
		},
	}
	err := suite.client.Create(context.Background(), sa)
	suite.Require().NoError(err, "failed to create service account")

	// Grant cluster-admin role to the ServiceAccount for API discovery
	suite.grantClusterAdminToSA("test-sa", clusterAccessNamespace)

	// Create ClusterAccess with service account auth
	// The reconciler generates a token and stores SA details in metadata
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{
			Name: "serviceaccount-test",
		},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host:                suite.targetHost,
			RequestIdentityMode: pmgatewayv1alpha1.RequestIdentityModeServiceAccount,
			CA: &pmgatewayv1alpha1.CAConfig{
				SecretRef: &pmgatewayv1alpha1.SecretKeyRef{
					SecretReference: corev1.SecretReference{
						Name:      "ca-secret",
						Namespace: clusterAccessNamespace,
					},
					Key: "ca.crt",
				},
			},
			Auth: &pmgatewayv1alpha1.AuthConfig{
				ServiceAccountRef: &pmgatewayv1alpha1.ServiceAccountRef{
					Name:      "test-sa",
					Namespace: clusterAccessNamespace,
				},
			},
		},
	}
	err = suite.client.Create(context.Background(), clusterAccess)
	suite.Require().NoError(err, "failed to create ClusterAccess")

	// Wait for schema file to be generated
	raw := suite.waitForSchemaFile("single-serviceaccount-test")

	// Verify schema metadata has SA auth type and details
	metadata, err := reconciler.ExtractClusterMetadataFromSchema(raw)
	suite.Require().NoError(err, "failed to extract metadata")

	suite.NotNil(metadata.Auth, "metadata should have auth")
	suite.Equal(pmgatewayv1alpha1.AuthTypeServiceAccount, metadata.Auth.Type, "auth type should be serviceAccount")
	suite.Equal("test-sa", metadata.Auth.SAName, "SA name should match")
	suite.Equal(clusterAccessNamespace, metadata.Auth.SANamespace, "SA namespace should match")
	suite.NotEmpty(metadata.Auth.Token, "SA auth should have generated token")
	suite.Equal(pmgatewayv1alpha1.RequestIdentityModeServiceAccount, metadata.RequestIdentityMode)
}

func (suite *ClusterAccessControllerTestSuite) TestServiceAccountRequestIdentityRequiresServiceAccountRef() {
	clusterAccess := &pmgatewayv1alpha1.ClusterAccess{
		ObjectMeta: metav1.ObjectMeta{Name: "trusted-without-serviceaccount"},
		Spec: pmgatewayv1alpha1.ClusterAccessSpec{
			Host:                suite.targetHost,
			RequestIdentityMode: pmgatewayv1alpha1.RequestIdentityModeServiceAccount,
		},
	}

	err := suite.client.Create(context.Background(), clusterAccess)
	suite.Require().Error(err)
	suite.Contains(err.Error(), "requestIdentityMode serviceAccount requires auth.serviceAccountRef")
}

func (suite *ClusterAccessControllerTestSuite) TestCustomPathSchemaCleanup() {
	const (
		name       = "custom-path-cleanup"
		schemaPath = "custom-schema-path"
		schemaName = "single-" + schemaPath
	)

	suite.createKubeconfigClusterAccess(name, schemaPath)
	suite.waitForSchemaFile(schemaName)
	clusterAccess := suite.waitForSchemaCleanupFinalizer(name)

	err := suite.client.Delete(context.Background(), clusterAccess)
	suite.Require().NoError(err)

	suite.waitForSchemaFileDeleted(schemaName)
	suite.waitForClusterAccessDeleted(name)
}

func (suite *ClusterAccessControllerTestSuite) TestDefaultPathSchemaCleanup() {
	const (
		name       = "default-path-cleanup"
		schemaName = "single-" + name
	)

	suite.createKubeconfigClusterAccess(name, "")
	suite.waitForSchemaFile(schemaName)
	clusterAccess := suite.waitForSchemaCleanupFinalizer(name)

	err := suite.client.Delete(context.Background(), clusterAccess)
	suite.Require().NoError(err)

	suite.waitForSchemaFileDeleted(schemaName)
	suite.waitForClusterAccessDeleted(name)
}

func (suite *ClusterAccessControllerTestSuite) TestCustomPathCleanupAllowsMissingSchema() {
	const (
		name       = "missing-schema-cleanup"
		schemaPath = "missing-schema-path"
		schemaName = "single-" + schemaPath
	)

	suite.createKubeconfigClusterAccess(name, schemaPath)
	suite.waitForSchemaFile(schemaName)
	clusterAccess := suite.waitForSchemaCleanupFinalizer(name)

	schemaFilePath := filepath.Join(suite.listenerCfg.Options.SchemasDir, schemaName)
	err := os.Remove(schemaFilePath)
	suite.Require().NoError(err)

	err = suite.client.Delete(context.Background(), clusterAccess)
	suite.Require().NoError(err)

	suite.waitForClusterAccessDeleted(name)
}

func (suite *ClusterAccessControllerTestSuite) TestCustomPathCleanupRetriesAfterFailure() {
	const (
		name       = "retry-schema-cleanup"
		schemaPath = "retry-schema-path"
		schemaName = "single-" + schemaPath
	)

	suite.createKubeconfigClusterAccess(name, schemaPath)
	suite.waitForSchemaFile(schemaName)
	clusterAccess := suite.waitForSchemaCleanupFinalizer(name)

	suite.schemaHandler.failDelete.Store(true)
	defer suite.schemaHandler.failDelete.Store(false)

	err := suite.client.Delete(context.Background(), clusterAccess)
	suite.Require().NoError(err)

	suite.Eventually(func() bool {
		current := &pmgatewayv1alpha1.ClusterAccess{}
		if err := suite.client.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: name}, current); err != nil {
			return false
		}
		return !current.DeletionTimestamp.IsZero() && slices.Contains(current.Finalizers, clusteraccess.SchemaCleanupFinalizer)
	}, 10*time.Second, 250*time.Millisecond,
		"expected cleanup failure to retain the finalizer")

	suite.schemaHandler.failDelete.Store(false)

	suite.waitForSchemaFileDeleted(schemaName)
	suite.waitForClusterAccessDeleted(name)
}
