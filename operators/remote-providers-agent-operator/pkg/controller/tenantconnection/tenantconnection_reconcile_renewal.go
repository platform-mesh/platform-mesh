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

package tenantconnection

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"

	remotev1alpha1 "go.platform-mesh.io/apis/providers/remote/v1alpha1"
	"go.platform-mesh.io/golang-commons/logger"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// minRenewalRequeue is the shortest requeue of the renewal step.
const minRenewalRequeue = time.Minute

// renewalReconciler derives the TenantConnection's phase from the SA token
// in its kubeconfig Secret, and renews the token before it expires. The
// current kubeconfig is used to call TokenRequest against kcp; the
// renewed token is written back into the same Secret.
//
// The tokens are not verified: the current one comes from PM, the renewed one
// from the server in the kubeconfig. That is why requeues are kept between
// minRenewalRequeue and ttl.
type renewalReconciler struct {
	client ctrlruntimeclient.Client

	ttl                      time.Duration
	renewalThresholdFraction float64
	allowPrivateAddresses    bool
	mintSAToken              func(ctx context.Context, kubeconfig *clientcmdapi.Config, saNamespace, saName string, ttl time.Duration, allowPrivateAddresses bool) (string, error)
}

func (r *renewalReconciler) reconcile(ctx context.Context, tenantConn *remotev1alpha1.TenantConnection, secret *corev1.Secret) (result, error) {
	if !tenantConn.DeletionTimestamp.IsZero() {
		return result{}, nil
	}
	log := logger.LoadLoggerFromContext(ctx)

	kubeconfig, err := loadKubeconfig(secret)
	if err != nil {
		return renewalFailed(tenantConn, fmt.Errorf("load kubeconfig from Secret %q: %w", secret.Name, err))
	}
	currentToken, err := currentTokenFromKubeconfig(kubeconfig)
	if err != nil {
		return renewalFailed(tenantConn, fmt.Errorf("read current token: %w", err))
	}
	current, err := parseSAToken(currentToken)
	if err != nil {
		return renewalFailed(tenantConn, fmt.Errorf("parse current SA token: %w", err))
	}

	// If the token's exp is in the past, it is no longer renewable
	// against kcp. Mark the TenantConnection Revoked and wait: a fresh
	// delivery from PM rewrites the Secret, which brings us back here.
	//
	// TODO: garbage-collect TenantConnections that stay Revoked. PM
	// re-delivers live Connections every 30 minutes, so one that is
	// Revoked much longer than that will not come back (Connection
	// deleted and its best-effort DELETE lost, SA deleted, token rejected,
	// PM gone). Use the Renewed=False/TokenExpired condition's
	// lastTransitionTime to see since when, and delete the kubeconfig Secret
	// after a configurable TTL; the TenantConnection follows. A later
	// delivery recreates both.
	if !current.expiresAt.IsZero() && !time.Now().Before(current.expiresAt) {
		if tenantConn.Status.Phase != remotev1alpha1.TenantConnectionPhaseRevoked {
			log.Info().Time("exp", current.expiresAt).Msg("SA token expired, marking TenantConnection Revoked")
			tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseRevoked
		}
		setRenewed(tenantConn, metav1.ConditionFalse, remotev1alpha1.TenantConnectionTokenExpiredReason,
			fmt.Sprintf("the token expired at %s; waiting for Platform Mesh to deliver a new one", current.expiresAt.UTC().Format(time.RFC3339)))
		return result{}, nil
	}

	if tenantConn.Status.Phase != remotev1alpha1.TenantConnectionPhaseActive {
		log.Info().Str("previousPhase", tenantConn.Status.Phase).Msg("SA token valid, marking TenantConnection Active")
		tenantConn.Status.Phase = remotev1alpha1.TenantConnectionPhaseActive
	}

	// If the token has a real exp and plenty of life remains, come back later.
	if !current.expiresAt.IsZero() {
		if untilRenewal := r.untilRenewal(current); untilRenewal > 0 {
			requeueAfter := r.boundRequeue(untilRenewal)
			log.Debug().Time("exp", current.expiresAt).Dur("requeueAfter", requeueAfter).Msg("SA token still fresh, requeuing")
			setRenewed(tenantConn, metav1.ConditionTrue, remotev1alpha1.TenantConnectionTokenValidReason, tokenValidMessage)
			return result{requeueAfter: requeueAfter}, nil
		}
	}

	sa := current.namespace + "/" + current.name
	if current.expiresAt.IsZero() {
		log.Info().Str("sa", sa).Msg("SA token has no exp, renewing via TokenRequest")
	} else {
		log.Info().Str("sa", sa).Time("exp", current.expiresAt).Msg("SA token near expiry, renewing")
	}

	newToken, err := r.mintSAToken(ctx, kubeconfig, current.namespace, current.name, r.ttl, r.allowPrivateAddresses)
	if err != nil {
		log.Error().Err(err).Str("sa", sa).Msg("TokenRequest failed")
		return renewalFailed(tenantConn, fmt.Errorf("mint SA token: %w", err))
	}
	// Do not replace a working token with one the next reconcile could not
	// parse or renew.
	renewed, err := parseSAToken(newToken)
	if err != nil {
		return renewalFailed(tenantConn, fmt.Errorf("parse renewed SA token: %w", err))
	}
	if !time.Now().Before(renewed.expiresAt) {
		return renewalFailed(tenantConn, fmt.Errorf("renewed SA token has no exp or has already expired"))
	}

	if err := r.writeKubeconfigWithToken(ctx, secret, kubeconfig, newToken); err != nil {
		return result{}, fmt.Errorf("write renewed kubeconfig Secret %q: %w", secret.Name, err)
	}

	now := metav1.Now()
	tenantConn.Status.LastRefreshed = &now
	setRenewed(tenantConn, metav1.ConditionTrue, remotev1alpha1.TenantConnectionTokenValidReason, tokenValidMessage)

	log.Info().Str("sa", sa).Time("newExp", renewed.expiresAt).Msg("SA token renewed")
	return result{requeueAfter: r.boundRequeue(r.untilRenewal(renewed))}, nil
}

const tokenValidMessage = "the token is valid and is renewed before it expires"

func setRenewed(tenantConn *remotev1alpha1.TenantConnection, status metav1.ConditionStatus, reason, msg string) {
	apimeta.SetStatusCondition(&tenantConn.Status.Conditions, metav1.Condition{
		Type:               remotev1alpha1.TenantConnectionRenewed,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: tenantConn.Generation,
	})
}

// renewalFailed sets Renewed=False/RenewalFailed with err as the message, and
// returns err.
func renewalFailed(tenantConn *remotev1alpha1.TenantConnection, err error) (result, error) {
	setRenewed(tenantConn, metav1.ConditionFalse, remotev1alpha1.TenantConnectionRenewalFailedReason, err.Error())
	return result{}, err
}

// untilRenewal returns how long until tok is due for renewal: once less
// than renewalThresholdFraction of its lifetime is left. Without iat, the
// lifetime is taken to be ttl. Zero or less means it is due now.
func (r *renewalReconciler) untilRenewal(tok parsedSAToken) time.Duration {
	lifetime := r.ttl
	if !tok.issuedAt.IsZero() && tok.expiresAt.After(tok.issuedAt) {
		lifetime = tok.expiresAt.Sub(tok.issuedAt)
	}
	return time.Until(tok.expiresAt) - time.Duration(float64(lifetime)*r.renewalThresholdFraction)
}

// boundRequeue limits d to between minRenewalRequeue and ttl.
func (r *renewalReconciler) boundRequeue(d time.Duration) time.Duration {
	return min(max(d, minRenewalRequeue), r.ttl)
}

// mintSAToken calls kcp's TokenRequest subresource for the given SA,
// using the current kubeconfig for authentication. Returns the new
// bearer token.
//
// The kubeconfig's server URL is chosen by the tenant. So unless
// allowPrivateAddresses is set, it refuses to connect to addresses that are
// not public.
func mintSAToken(ctx context.Context, kubeconfig *clientcmdapi.Config, saNamespace, saName string, ttl time.Duration, allowPrivateAddresses bool) (string, error) {
	restCfg, err := clientcmd.NewDefaultClientConfig(*kubeconfig, nil).ClientConfig()
	if err != nil {
		return "", fmt.Errorf("build REST config: %w", err)
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivateAddresses {
		dialer.Control = refuseNonPublicAddress
	}
	restCfg.Dial = dialer.DialContext
	httpClient, err := rest.HTTPClientFor(restCfg)
	if err != nil {
		return "", fmt.Errorf("build HTTP client: %w", err)
	}
	defer utilnet.CloseIdleConnectionsFor(httpClient.Transport)
	clientset, err := kubernetes.NewForConfigAndClient(restCfg, httpClient)
	if err != nil {
		return "", fmt.Errorf("build clientset: %w", err)
	}
	expirationSeconds := int64(ttl.Seconds())
	tr, err := clientset.CoreV1().ServiceAccounts(saNamespace).CreateToken(ctx, saName,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &expirationSeconds}},
		metav1.CreateOptions{},
	)
	if err != nil {
		return "", err
	}
	if tr.Status.Token == "" {
		return "", fmt.Errorf("TokenRequest for %s/%s returned empty token", saNamespace, saName)
	}
	return tr.Status.Token, nil
}

// sharedAddressSpace is 100.64.0.0/10 (RFC 6598), used by carrier-grade NAT
// and some cluster networks. netip does not count it as private.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// refuseNonPublicAddress is a net.Dialer Control function. It runs on the
// resolved IP being connected to, so DNS cannot point around it.
func refuseNonPublicAddress(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return err
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || sharedAddressSpace.Contains(ip) {
		return fmt.Errorf("refusing to connect to non-public address %s", ip)
	}
	return nil
}

// writeKubeconfigWithToken rewrites the kubeconfig in `secret` with
// `newToken` in every AuthInfo, then updates the Secret.
func (r *renewalReconciler) writeKubeconfigWithToken(ctx context.Context, secret *corev1.Secret, kubeconfig *clientcmdapi.Config, newToken string) error {
	for name, auth := range kubeconfig.AuthInfos {
		if auth == nil {
			continue
		}
		auth.Token = newToken
		kubeconfig.AuthInfos[name] = auth
	}
	bytes, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		return fmt.Errorf("serialize kubeconfig: %w", err)
	}
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	secret.Data[kubeconfigSecretKey] = bytes
	return r.client.Update(ctx, secret)
}

// kubeconfigSecretKey is the data key the server writes the kubeconfig under.
const kubeconfigSecretKey = "kubeconfig"

func loadKubeconfig(secret *corev1.Secret) (*clientcmdapi.Config, error) {
	raw, ok := secret.Data[kubeconfigSecretKey]
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("secret has no kubeconfig data")
	}
	return clientcmd.Load(raw)
}

// currentTokenFromKubeconfig returns the bearer token from the
// kubeconfig's current-context AuthInfo. Returns an error if no token
// is present.
func currentTokenFromKubeconfig(kubeconfig *clientcmdapi.Config) (string, error) {
	ctxName := kubeconfig.CurrentContext
	kctx, ok := kubeconfig.Contexts[ctxName]
	if !ok || kctx == nil {
		return "", fmt.Errorf("current-context %q not found", ctxName)
	}
	auth, ok := kubeconfig.AuthInfos[kctx.AuthInfo]
	if !ok || auth == nil {
		return "", fmt.Errorf("authinfo %q not found", kctx.AuthInfo)
	}
	if auth.Token == "" {
		return "", fmt.Errorf("authinfo %q has no token", kctx.AuthInfo)
	}
	return auth.Token, nil
}

type parsedSAToken struct {
	namespace string
	name      string
	issuedAt  time.Time
	expiresAt time.Time
}

// parseSAToken reads the namespace, name, iat and exp of a ServiceAccount
// token without verifying it. Both bound and legacy tokens carry
// system:serviceaccount:<ns>:<name> in sub.
func parseSAToken(token string) (parsedSAToken, error) {
	var claims jwt.RegisteredClaims
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())
	if _, _, err := parser.ParseUnverified(token, &claims); err != nil {
		return parsedSAToken{}, fmt.Errorf("parse claims: %w", err)
	}
	const prefix = "system:serviceaccount:"
	if !strings.HasPrefix(claims.Subject, prefix) {
		return parsedSAToken{}, fmt.Errorf("sub %q is not a ServiceAccount", claims.Subject)
	}

	nsName := strings.SplitN(strings.TrimPrefix(claims.Subject, prefix), ":", 2)
	if len(nsName) != 2 {
		return parsedSAToken{}, fmt.Errorf("sub %q does not encode ns:name", claims.Subject)
	}
	// The names end up in the TokenRequest path.
	if errs := validation.IsDNS1123Label(nsName[0]); len(errs) > 0 {
		return parsedSAToken{}, fmt.Errorf("sub %q has an invalid namespace: %s", claims.Subject, strings.Join(errs, "; "))
	}
	if errs := validation.IsDNS1123Subdomain(nsName[1]); len(errs) > 0 {
		return parsedSAToken{}, fmt.Errorf("sub %q has an invalid ServiceAccount name: %s", claims.Subject, strings.Join(errs, "; "))
	}

	parsed := parsedSAToken{
		namespace: nsName[0],
		name:      nsName[1],
	}
	if claims.IssuedAt != nil {
		parsed.issuedAt = claims.IssuedAt.Time
	}
	if claims.ExpiresAt != nil {
		parsed.expiresAt = claims.ExpiresAt.Time
	}
	return parsed, nil
}
