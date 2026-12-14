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

package v1alpha1

import (
	"context"
	"fmt"
	"slices"
	"strings"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
	mcruntime "sigs.k8s.io/multicluster-runtime"
)

func SetupAccountWebhookWithManager(mgr ctrl.Manager, validator *AccountValidator) error {
	return mcruntime.NewWebhookManagedBy(mgr, &Account{}).
		WithDefaulter(&AccountDefaulter{}).
		WithValidator(validator).
		Complete()
}

type AccountDefaulter struct{}

// Default implements admission.CustomDefaulter.
func (a *AccountDefaulter) Default(ctx context.Context, account *Account) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return err
	}

	account.Spec.Creator = &req.UserInfo.Username

	return nil
}

var _ admission.Defaulter[*Account] = &AccountDefaulter{}
var _ admission.Validator[*Account] = &AccountValidator{}

type AccountValidator struct {
	OrganizationNameDenyList []string
	AccountTypeAllowList     []AccountType

	// RequireOrganizationGroup lets a user create an organization only if
	// their groups contain OrganizationGroupPrefix followed by the
	// organization's name. For an issuer shared by all organizations, where
	// kcp accepts a token in the workspaces of an organization only with that
	// group: without it the creator could never enter what they created.
	RequireOrganizationGroup bool
	// OrganizationGroupPrefix is the prefix of the group as kcp sees it,
	// including the prefix kcp puts in front of every group of the issuer.
	OrganizationGroupPrefix string
}

// organizationGroupExemptGroups are the groups of identities that create
// organizations for others: kcp administrators, which no issuer can assert.
var organizationGroupExemptGroups = []string{"system:masters", "system:kcp:admin"}

// validateOrganizationGroup reports an error if the user of the admission
// request in ctx may not create the organization name.
func (v *AccountValidator) validateOrganizationGroup(ctx context.Context, name string) error {
	if !v.RequireOrganizationGroup {
		return nil
	}
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return fmt.Errorf("reading the admission request: %w", err)
	}
	group := v.OrganizationGroupPrefix + name
	for _, g := range req.UserInfo.Groups {
		if g == group || slices.Contains(organizationGroupExemptGroups, g) {
			return nil
		}
	}
	return fmt.Errorf("creating organization %q needs membership in the group %q", name, group)
}

func (v *AccountValidator) ValidateCreate(ctx context.Context, account *Account) (admission.Warnings, error) {
	accountType := string(account.Spec.Type)

	if !slices.Contains(v.AccountTypeAllowList, account.Spec.Type) {
		WebhookValidations.WithLabelValues("create", "denied", accountType).Inc()
		return nil, fmt.Errorf("account type %s not in allowlist", account.Spec.Type)
	}

	if account.Spec.Type != AccountTypeOrg {
		WebhookValidations.WithLabelValues("create", "allowed", accountType).Inc()
		return nil, nil
	}

	if len(strings.TrimSpace(account.Name)) < 3 {
		WebhookValidations.WithLabelValues("create", "denied", accountType).Inc()
		return nil, fmt.Errorf("organization name %q is too short, must be at least 3 characters", account.Name)
	}

	if slices.Contains(v.OrganizationNameDenyList, account.Name) {
		WebhookValidations.WithLabelValues("create", "denied", accountType).Inc()
		return nil, fmt.Errorf("organization name %q is not allowed", account.Name)
	}

	if err := v.validateOrganizationGroup(ctx, account.Name); err != nil {
		WebhookValidations.WithLabelValues("create", "denied", accountType).Inc()
		return nil, err
	}

	WebhookValidations.WithLabelValues("create", "allowed", accountType).Inc()
	return nil, nil
}

func (v *AccountValidator) ValidateUpdate(_ context.Context, _, account *Account) (admission.Warnings, error) {
	accountType := string(account.Spec.Type)

	if !slices.Contains(v.AccountTypeAllowList, account.Spec.Type) {
		WebhookValidations.WithLabelValues("update", "denied", accountType).Inc()
		return nil, fmt.Errorf("account type %s not in allowlist", account.Spec.Type)
	}

	if account.Spec.Type != AccountTypeOrg {
		WebhookValidations.WithLabelValues("update", "allowed", accountType).Inc()
		return nil, nil
	}

	if len(strings.TrimSpace(account.Name)) < 3 {
		WebhookValidations.WithLabelValues("update", "denied", accountType).Inc()
		return nil, fmt.Errorf("organization name %q is too short, must be at least 3 characters", account.Name)
	}

	if slices.Contains(v.OrganizationNameDenyList, account.Name) {
		WebhookValidations.WithLabelValues("update", "denied", accountType).Inc()
		return nil, fmt.Errorf("organization name %q is not allowed", account.Name)
	}

	WebhookValidations.WithLabelValues("update", "allowed", accountType).Inc()
	return nil, nil
}

func (v *AccountValidator) ValidateDelete(_ context.Context, _ *Account) (admission.Warnings, error) {
	return nil, nil
}
