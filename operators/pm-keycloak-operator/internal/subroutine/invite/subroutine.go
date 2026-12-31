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

package invite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/coreos/go-oidc"
	"golang.org/x/oauth2/clientcredentials"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	"go.platform-mesh.io/golang-commons/controller/lifecycle/ratelimiter"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/pm-keycloak-operator/internal/client"
	"go.platform-mesh.io/pm-keycloak-operator/pkg/config"
	"go.platform-mesh.io/subroutines"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mccontext "sigs.k8s.io/multicluster-runtime/pkg/context"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

const (
	RequiredActionVerifyEmail    string = "VERIFY_EMAIL"
	RequiredActionUpdatePassword string = "UPDATE_PASSWORD"
	UserDefaultPasswordType      string = "password"
	UserDefaultPasswordValue     string = "password"

	// InvitationEmailSentCondition records whether Keycloak sent the invitation email.
	// While it is not True, the email is retried for a user that this Invite created.
	InvitationEmailSentCondition = "InvitationEmailSent"
	ReasonEmailPending           = "Pending"
	ReasonEmailSent              = "Sent"
	ReasonEmailFailed            = "SendFailed"
	ReasonUserAlreadyExists      = "UserAlreadyExists"
)

// clusterNotReadyRequeue is how long to wait before retrying when the core
// provider has not engaged the Invite's cluster yet (it engages later than
// the keycloak provider on a fresh workspace).
const clusterNotReadyRequeue = 5 * time.Second

// userCreationClockSkew is how much earlier than the Invite a Keycloak user can have been
// created and still count as created for this Invite. It covers clock differences between
// Keycloak and the API server.
const userCreationClockSkew = 5 * time.Minute

type subroutine struct {
	keycloakBaseURL    string
	baseDomain         string
	keycloak           *http.Client
	kcpClientGetter    client.KCPClientGetter
	setDefaultPassword bool
	// defaultPasswordPermanent leaves the default password in place: no
	// password change at first login, the user is active right away.
	defaultPasswordPermanent bool
	limiter                  workqueue.TypedRateLimiter[*pmkeycloakv1alpha1.Invite]
}

type keycloakUser struct {
	ID               string               `json:"id,omitempty"`
	Email            string               `json:"email,omitempty"`
	CreatedTimestamp int64                `json:"createdTimestamp,omitempty"`
	RequiredActions  []string             `json:"requiredActions,omitempty"`
	Enabled          bool                 `json:"enabled,omitempty"`
	Credentials      []keycloakCredential `json:"credentials,omitempty"`
}

type keycloakCredential struct {
	Type      string `json:"type"`
	Value     string `json:"value"`
	Temporary bool   `json:"temporary"`
}

type keycloakClient struct {
	ID       string `json:"id,omitempty"`
	ClientID string `json:"clientId,omitempty"`
}

func New(ctx context.Context, cfg *config.Config, kcpClientGetter client.KCPClientGetter) (*subroutine, error) {
	issuer := fmt.Sprintf("%s/realms/master", cfg.Keycloak.BaseURL)
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, fmt.Errorf("creating OIDC provider: %w", err)
	}

	cCfg := clientcredentials.Config{
		ClientID:     cfg.Keycloak.ClientID,
		ClientSecret: cfg.Keycloak.ClientSecret,
		TokenURL:     provider.Endpoint().TokenURL,
	}

	httpClient := cCfg.Client(ctx)

	lim, err := ratelimiter.NewObjectRateLimiter[*pmkeycloakv1alpha1.Invite](
		ratelimiter.NewConfig())
	if err != nil {
		return nil, fmt.Errorf("creating RateLimiter: %w", err)
	}

	return &subroutine{
		keycloakBaseURL:          cfg.Keycloak.BaseURL,
		baseDomain:               cfg.BaseDomain,
		keycloak:                 httpClient,
		kcpClientGetter:          kcpClientGetter,
		setDefaultPassword:       cfg.SetDefaultPassword,
		defaultPasswordPermanent: cfg.DefaultPasswordPermanent,
		limiter:                  lim,
	}, nil
}

var _ subroutines.Processor = &subroutine{}

func (s *subroutine) GetName() string { return "Invite" }

func (s *subroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	invite := obj.(*pmkeycloakv1alpha1.Invite)
	log := logger.LoadLoggerFromContext(ctx)

	log.Debug().Str("email", invite.Spec.Email).Msg("Processing invite")

	// Omit briefRepresentation so Keycloak returns requiredActions, which show whether the user finished account setup.
	v := url.Values{
		"email": {invite.Spec.Email},
		"exact": {"true"},
		"max":   {"1"},
	}

	clusterName, ok := mccontext.ClusterFrom(ctx)
	if !ok {
		return subroutines.OK(), fmt.Errorf("failed to get cluster from context")
	}

	// AccountInfos are served by the core export, not the one this Invite came through.
	cl, err := s.kcpClientGetter.NewClientForLogicalCluster(ctx, string(config.ProviderClusterName(config.CoreProviderName, clusterName)))
	if errors.Is(err, multicluster.ErrClusterNotFound) {
		log.Info().Err(err).Msg("cluster not engaged by the core provider yet, requeueing")
		return subroutines.Pending(clusterNotReadyRequeue, "waiting for the core provider to engage the cluster"), nil
	}
	if err != nil {
		return subroutines.OK(), fmt.Errorf("failed to get client for cluster %q: %w", clusterName, err)
	}

	var accountInfo pmcorev1alpha1.AccountInfo
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &accountInfo); err != nil {
		log.Err(err).Msg("Failed to get AccountInfo")
		return subroutines.OK(), err
	}

	realm := accountInfo.Spec.Organization.Name
	if realm == "" {
		log.Error().Msg("Organization name is empty in AccountInfo")
		return subroutines.OK(), fmt.Errorf("organization name is empty in AccountInfo")
	}

	res, err := s.keycloak.Get(fmt.Sprintf("%s/admin/realms/%s/users?%s", s.keycloakBaseURL, realm, v.Encode()))
	if err != nil {
		log.Err(err).Msg("Failed to query users")
		return subroutines.OK(), err
	}
	defer res.Body.Close() //nolint:errcheck
	if res.StatusCode != http.StatusOK {
		return subroutines.OK(), fmt.Errorf("failed to query users: %s", res.Status)
	}

	var users []keycloakUser
	if err = json.NewDecoder(res.Body).Decode(&users); err != nil {
		return subroutines.OK(), err
	}

	if len(users) != 0 {
		if !invitationEmailOwed(invite, users[0]) {
			log.Info().Str("email", invite.Spec.Email).Msg("User already exists, skipping invite")
			sent := meta.FindStatusCondition(invite.Status.Conditions, InvitationEmailSentCondition)
			if sent == nil || sent.Status != metav1.ConditionTrue || sent.ObservedGeneration != invite.GetGeneration() {
				setInvitationEmailCondition(invite, metav1.ConditionTrue, ReasonUserAlreadyExists, "user already exists, invitation email not needed")
			}
			s.limiter.Forget(invite)
			return subroutines.OK(), nil
		}
		// The user was created for this Invite and has not finished account setup,
		// and Keycloak has not sent the invitation email yet (for example after an SMTP failure).
		log.Info().Str("email", invite.Spec.Email).Msg("Invitation email not sent yet, retrying")
		retryClientID, err := oidcClientID(accountInfo, realm)
		if err != nil {
			return subroutines.OK(), err
		}
		return s.sendInvitationEmail(ctx, invite, realm, users[0].ID, retryClientID)
	}

	log.Info().Str("email", invite.Spec.Email).Msg("User does not exist, creating user and sending invite")

	clientID, err := oidcClientID(accountInfo, realm)
	if err != nil {
		return subroutines.OK(), err
	}

	clientQueryParams := url.Values{
		"clientId": {clientID},
	}

	res, err = s.keycloak.Get(fmt.Sprintf("%s/admin/realms/%s/clients?%s", s.keycloakBaseURL, realm, clientQueryParams.Encode()))
	if err != nil {
		log.Err(err).Msg("Failed to verify client exists")
		return subroutines.OK(), err
	}
	defer res.Body.Close() //nolint:errcheck

	if res.StatusCode != http.StatusOK {
		return subroutines.OK(), fmt.Errorf("failed to verify client exists: %s", res.Status)
	}

	var clients []keycloakClient
	if err = json.NewDecoder(res.Body).Decode(&clients); err != nil {
		return subroutines.OK(), err
	}

	if len(clients) == 0 {
		log.Info().Str("clientId", clientID).Msg("Client does not exist yet, requeuing")
		return subroutines.StopWithRequeue(s.limiter.When(invite), "client does not exist yet"), nil
	}

	log.Debug().Str("clientId", clientID).Msg("Client verified")

	// Create user
	newUser := keycloakUser{
		Email:           invite.Spec.Email,
		RequiredActions: []string{RequiredActionUpdatePassword, RequiredActionVerifyEmail},
		Enabled:         true,
	}

	if s.setDefaultPassword {
		newUser.RequiredActions = []string{RequiredActionUpdatePassword}
		if s.defaultPasswordPermanent {
			newUser.RequiredActions = nil
		}
		newUser.Credentials = []keycloakCredential{
			{
				Type:      UserDefaultPasswordType,
				Value:     UserDefaultPasswordValue,
				Temporary: !s.defaultPasswordPermanent,
			},
		}
	}

	var buffer bytes.Buffer
	if err = json.NewEncoder(&buffer).Encode(&newUser); err != nil {
		return subroutines.OK(), err
	}

	res, err = s.keycloak.Post(fmt.Sprintf("%s/admin/realms/%s/users", s.keycloakBaseURL, realm), "application/json", &buffer)
	if err != nil {
		return subroutines.OK(), fmt.Errorf("posting to Keycloak to create user: %w", err)
	}
	defer res.Body.Close() //nolint:errcheck

	if res.StatusCode != http.StatusCreated {
		return subroutines.OK(), fmt.Errorf("keycloak returned non-201 status code: %s", res.Status)
	}
	setInvitationEmailCondition(invite, metav1.ConditionFalse, ReasonEmailPending, "user created, invitation email not sent yet")

	res, err = s.keycloak.Get(fmt.Sprintf("%s/admin/realms/%s/users?%s", s.keycloakBaseURL, realm, v.Encode()))
	if err != nil {
		log.Err(err).Msg("Failed to query users")
		return subroutines.OK(), err
	}
	defer res.Body.Close() //nolint:errcheck

	if res.StatusCode != http.StatusOK {
		return subroutines.OK(), fmt.Errorf("failed to query users: %s", res.Status)
	}

	if err = json.NewDecoder(res.Body).Decode(&users); err != nil {
		return subroutines.OK(), err
	}
	if len(users) == 0 {
		return subroutines.OK(), fmt.Errorf("created user not found in realm %s", realm)
	}

	newUser = users[0]

	log.Debug().Str("email", invite.Spec.Email).Str("id", newUser.ID).Msg("User created")

	return s.sendInvitationEmail(ctx, invite, realm, newUser.ID, clientID)
}

// sendInvitationEmail asks Keycloak to send the required actions email and records the result
// in the InvitationEmailSent condition of the Invite.
//
// A failed email does not fail the subroutine. The user exists, so the Invite is ready, and
// an organization initializer that waits for the Invite is not blocked by a mail server
// problem. The subroutine requeues the Invite with backoff and sends the email again.
func (s *subroutine) sendInvitationEmail(ctx context.Context, invite *pmkeycloakv1alpha1.Invite, realm, userID, clientID string) (subroutines.Result, error) {
	log := logger.LoadLoggerFromContext(ctx)

	queryParams := url.Values{
		"redirect_uri": {fmt.Sprintf("https://%s.%s/", realm, s.baseDomain)},
		"client_id":    {clientID},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("%s/admin/realms/%s/users/%s/execute-actions-email?%s", s.keycloakBaseURL, realm, userID, queryParams.Encode()), http.NoBody)
	if err != nil {
		return subroutines.OK(), err
	}

	// The status and the returned error get a short message only. A transport error can
	// contain the admin URL or the body of a token response.
	res, err := s.keycloak.Do(req)
	if err != nil {
		log.Err(err).Msg("Failed to send invite email")
		setInvitationEmailCondition(invite, metav1.ConditionFalse, ReasonEmailFailed, "the request to Keycloak failed")
		return subroutines.OKWithRequeue(s.limiter.When(invite)), nil
	}
	defer res.Body.Close() //nolint:errcheck
	if res.StatusCode != http.StatusNoContent {
		msg := fmt.Sprintf("Keycloak returned %s", res.Status)
		log.Error().Str("status", res.Status).Msg("Failed to send invite email")
		setInvitationEmailCondition(invite, metav1.ConditionFalse, ReasonEmailFailed, msg)
		return subroutines.OKWithRequeue(s.limiter.When(invite)), nil
	}

	setInvitationEmailCondition(invite, metav1.ConditionTrue, ReasonEmailSent, "Keycloak sent the invitation email")
	log.Info().Str("email", invite.Spec.Email).Msg("Invite sent")

	s.limiter.Forget(invite)
	return subroutines.OK(), nil
}

// invitationEmailOwed reports whether an existing user still needs the invitation email of this
// Invite: Keycloak has not sent the email for the current spec yet, the user was not created
// before the Invite, and the user has not finished account setup. The check uses the Keycloak
// user and not only the Invite status, because the status write after user creation can fail.
// Checking the creation timestamp avoids emailing pre-existing users who still have
// UPDATE_PASSWORD pending.
func invitationEmailOwed(invite *pmkeycloakv1alpha1.Invite, user keycloakUser) bool {
	// A True condition from an older generation can belong to another email address.
	sent := meta.FindStatusCondition(invite.Status.Conditions, InvitationEmailSentCondition)
	if sent != nil && sent.Status == metav1.ConditionTrue && sent.ObservedGeneration == invite.GetGeneration() {
		return false
	}
	if !slices.Contains(user.RequiredActions, RequiredActionUpdatePassword) {
		return false
	}
	created := time.UnixMilli(user.CreatedTimestamp)
	return !created.Before(invite.CreationTimestamp.Add(-userCreationClockSkew))
}

func setInvitationEmailCondition(invite *pmkeycloakv1alpha1.Invite, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&invite.Status.Conditions, metav1.Condition{
		Type:               InvitationEmailSentCondition,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: invite.GetGeneration(),
	})
}

func oidcClientID(accountInfo pmcorev1alpha1.AccountInfo, realm string) (string, error) {
	if accountInfo.Spec.OIDC == nil {
		return "", fmt.Errorf("AccountInfo OIDC is not configured yet")
	}
	oidcClient, ok := accountInfo.Spec.OIDC.Clients[realm]
	if !ok {
		return "", fmt.Errorf("failed to get oidc client for organization %s", realm)
	}
	return oidcClient.ClientID, nil
}

var _ subroutines.Subroutine = &subroutine{}
