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
	"testing"

	"github.com/stretchr/testify/assert"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAccountValidator_ValidateCreate(t *testing.T) {
	tests := []struct {
		name        string
		account     *Account
		denyList    []string
		expectError bool
		errorMsg    string
	}{
		{
			name: "denied organization name",
			account: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: true,
			errorMsg:    `organization name "admin" is not allowed`,
		},
		{
			name: "allowed organization name",
			account: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "my-org"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: false,
		},
		{
			name: "non-organization account with denied name",
			account: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "account"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: false,
		},
		{
			name: "empty deny list",
			account: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{},
			expectError: false,
		},
		{
			name: "deny less than 3 characters",
			account: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "gk"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{},
			expectError: true,
			errorMsg:    `organization name "gk" is too short, must be at least 3 characters`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := &AccountValidator{OrganizationNameDenyList: tt.denyList, AccountTypeAllowList: []AccountType{AccountTypeAccount, AccountTypeOrg}}
			_, err := validator.ValidateCreate(context.Background(), tt.account)

			if tt.expectError {
				assert.Error(t, err)
				assert.EqualError(t, err, tt.errorMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestAccountValidator_ValidateUpdate(t *testing.T) {
	tests := []struct {
		name        string
		oldAccount  *Account
		newAccount  *Account
		denyList    []string
		expectError bool
		errorMsg    string
	}{
		{
			name: "organization name in deny list on update",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "my-org"},
				Spec:       AccountSpec{Type: "org"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: true,
			errorMsg:    `organization name "admin" is not allowed`,
		},
		{
			name: "allowed organization name on update",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "my-org"},
				Spec:       AccountSpec{Type: "org"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "updated-org"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: false,
		},
		{
			name: "changing from account to organization with denied name",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "account"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: true,
			errorMsg:    `organization name "admin" is not allowed`,
		},
		{
			name: "changing from account to organization with allowed name",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "my-account"},
				Spec:       AccountSpec{Type: "account"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "my-account"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: false,
		},
		{
			name: "changing from organization to account with denied name",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "org"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "account"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: false,
		},
		{
			name: "updating account with denied name",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "account"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "account"},
			},
			denyList:    []string{"admin", "root", "system"},
			expectError: false,
		},
		{
			name: "empty deny list",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "my-org"},
				Spec:       AccountSpec{Type: "org"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "admin"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{},
			expectError: false,
		},
		{
			name: "deny less than 3 characters",
			oldAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "gke"},
				Spec:       AccountSpec{Type: "org"},
			},
			newAccount: &Account{
				ObjectMeta: metav1.ObjectMeta{Name: "gk"},
				Spec:       AccountSpec{Type: "org"},
			},
			denyList:    []string{},
			expectError: true,
			errorMsg:    `organization name "gk" is too short, must be at least 3 characters`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := &AccountValidator{OrganizationNameDenyList: tt.denyList, AccountTypeAllowList: []AccountType{AccountTypeAccount, AccountTypeOrg}}
			_, err := validator.ValidateUpdate(context.Background(), tt.oldAccount, tt.newAccount)

			if tt.expectError {
				assert.Error(t, err)
				assert.EqualError(t, err, tt.errorMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestCreatorPublicationCannotBeReset(t *testing.T) {
	const marker = pmauthorization.CreatorPublishedAnnotation
	v := &AccountValidator{AccountTypeAllowList: []AccountType{AccountTypeAccount}}
	old := &Account{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{marker: "true"}}, Spec: AccountSpec{Type: AccountTypeAccount}}
	for _, value := range []string{"", "false", "true"} {
		next := old.DeepCopy()
		next.Annotations = map[string]string{}
		if value != "" {
			next.Annotations[marker] = value
		}
		_, err := v.ValidateUpdate(t.Context(), old, next)
		if (err == nil) != (value == "true") {
			t.Fatalf("marker %q: unexpected error %v", value, err)
		}
	}
}
