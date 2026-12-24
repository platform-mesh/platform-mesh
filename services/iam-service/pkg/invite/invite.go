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

// Package invite creates Invite resources for users unknown to the identity
// provider. Every access backend uses it before assigning roles to an email.
package invite

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"net/mail"
	"strings"

	pmkeycloakv1alpha1 "go.platform-mesh.io/apis/keycloak/v1alpha1"
	"go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/iam-service/pkg/graph"
	"go.platform-mesh.io/iam-service/pkg/workspace"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// EmailHashLabel marks an Invite with the hash of its email.
const EmailHashLabel = "platform-mesh.io/invite-email-hash"

// IDMUserChecker checks if a user exists in the Identity Management system.
type IDMUserChecker interface {
	UserByMail(ctx context.Context, userID string) (*graph.User, error)
}

// Inviter creates Invites in the workspace a role is assigned in.
type Inviter struct {
	clients workspace.ClientFactory
	idm     IDMUserChecker
}

// New returns an Inviter.
func New(clients workspace.ClientFactory, idm IDMUserChecker) *Inviter {
	return &Inviter{clients: clients, idm: idm}
}

// EmailToLabelValue converts an email address to a valid Kubernetes label value
// by creating a SHA-1 hash. This ensures the value meets Kubernetes label requirements:
// - 63 characters or less
// - alphanumeric characters only
func EmailToLabelValue(email string) string {
	hash := sha1.Sum([]byte(email))
	return hex.EncodeToString(hash[:])
}

// WorkspacePath returns the workspace a role on rctx is managed in: the
// account's own workspace for Accounts, otherwise the account path itself.
func WorkspacePath(rctx graph.ResourceContext) string {
	if rctx.Group == "core.platform-mesh.io" && rctx.Kind == "Account" {
		return fmt.Sprintf("%s:%s", rctx.AccountPath, rctx.Resource.Name)
	}
	return rctx.AccountPath
}

// EnsureInvited checks if a user exists in the IDM system and creates an Invite if not.
func (i *Inviter) EnsureInvited(ctx context.Context, userEmail string, rctx graph.ResourceContext) error {
	if strings.TrimSpace(userEmail) == "" {
		return fmt.Errorf("invite email is required")
	}
	log := logger.LoadLoggerFromContext(ctx).MustChildLoggerWithAttributes("email", sanitizeUserID(userEmail))

	usr, err := i.idm.UserByMail(ctx, userEmail)
	if err != nil {
		return errors.Wrap(err, "failed to check if user %s exists in IDM system", sanitizeUserID(userEmail))
	}
	if usr != nil {
		// User exists, no invite needed
		return nil
	}

	log.Debug().Msg("User not found in IDM system, will create Invite")

	if i.clients == nil {
		return fmt.Errorf("invitations are unavailable without an identity provider")
	}
	path := WorkspacePath(rctx)
	wsClient, err := i.clients.New(ctx, multicluster.ClusterName(path))
	if err != nil {
		return errors.Wrap(err, "failed to create workspace client for path %s", path)
	}

	if err := CreateIfNotExists(ctx, wsClient, userEmail); err != nil {
		return errors.Wrap(err, "failed to create Invite for user %s", sanitizeUserID(userEmail))
	}
	return nil
}

// CreateIfNotExists creates an Invite resource for the user unless one exists.
func CreateIfNotExists(ctx context.Context, wsClient ctrlruntimeclient.Client, userEmail string) error {
	// Validate email format
	if _, err := mail.ParseAddress(userEmail); err != nil {
		return errors.Wrap(err, "invalid email format for %s", sanitizeUserID(userEmail))
	}

	if strings.TrimSpace(userEmail) == "" {
		return fmt.Errorf("invite email is required")
	}
	log := logger.LoadLoggerFromContext(ctx).MustChildLoggerWithAttributes("email", sanitizeUserID(userEmail))

	// Check if an Invite already exists for this email using label selector
	// Use hash of email as label value since email contains invalid characters (@, .)
	emailHash := EmailToLabelValue(userEmail)
	inviteList := &pmkeycloakv1alpha1.InviteList{}
	if err := wsClient.List(ctx, inviteList, ctrlruntimeclient.MatchingLabels{EmailHashLabel: emailHash}); err != nil { // coverage-ignore
		return errors.Wrap(err, "failed to list existing Invites for %s", sanitizeUserID(userEmail))
	}

	if len(inviteList.Items) > 0 {
		log.Debug().Str("inviteName", inviteList.Items[0].Name).Msg("Invite already exists")
		return nil
	}

	invite := &pmkeycloakv1alpha1.Invite{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: "invite-",
			Labels:       map[string]string{EmailHashLabel: emailHash},
		},
		Spec: pmkeycloakv1alpha1.InviteSpec{
			Email: userEmail,
		},
	}

	if err := wsClient.Create(ctx, invite); err != nil { // coverage-ignore
		return errors.Wrap(err, "failed to create Invite resource for %s", sanitizeUserID(userEmail))
	}

	log.Info().Str("inviteName", invite.Name).Msg("Successfully created Invite resource")
	return nil
}

// sanitizeUserID returns the first 3 characters of userID followed by *** to
// avoid logging PII.
func sanitizeUserID(userID string) string {
	if len(userID) <= 3 {
		return userID
	}
	return userID[:3] + "***"
}
