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

package componentsready_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/subroutines/componentsready"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestProcess(t *testing.T) {
	cond := func(t string, s metav1.ConditionStatus, msg string) metav1.Condition {
		return metav1.Condition{Type: t, Status: s, Message: msg}
	}
	for _, tc := range []struct {
		name       string
		typ        pmcorev1alpha1.AccountType
		conditions []metav1.Condition
		wantWait   string
	}{
		{name: "an expected component has not reported", wantWait: "waiting for AuthorizationReady (not reported yet)"},
		{
			name:     "an organization waits for its own components besides",
			typ:      pmcorev1alpha1.AccountTypeOrg,
			wantWait: "waiting for AuthorizationReady (not reported yet), IdentityReady (not reported yet)",
		},
		{
			name:       "an organization with one component done",
			typ:        pmcorev1alpha1.AccountTypeOrg,
			conditions: []metav1.Condition{cond("AuthorizationReady", metav1.ConditionTrue, "")},
			wantWait:   "waiting for IdentityReady (not reported yet)",
		},
		{
			name: "an organization with its components done",
			typ:  pmcorev1alpha1.AccountTypeOrg,
			conditions: []metav1.Condition{
				cond("AuthorizationReady", metav1.ConditionTrue, ""),
				cond("IdentityReady", metav1.ConditionTrue, ""),
			},
		},
		{
			name: "a component nobody expects is waited for once it reported",
			conditions: []metav1.Condition{
				cond("AuthorizationReady", metav1.ConditionTrue, ""),
				cond("OtherReady", metav1.ConditionFalse, "busy"),
			},
			wantWait: "waiting for OtherReady (busy)",
		},
		{
			name: "own conditions do not count",
			conditions: []metav1.Condition{
				cond("AuthorizationReady", metav1.ConditionTrue, ""),
				cond("WorkspaceSubroutine", metav1.ConditionFalse, ""),
				cond("Ready", metav1.ConditionFalse, ""),
				cond(componentsready.Name, metav1.ConditionUnknown, ""),
			},
		},
		{
			name:       "components done",
			conditions: []metav1.Condition{cond("AuthorizationReady", metav1.ConditionTrue, "")},
		},
		{
			name: "waits for every component that is not done",
			typ:  pmcorev1alpha1.AccountTypeOrg,
			conditions: []metav1.Condition{
				cond("IdentityReady", metav1.ConditionUnknown, ""),
				cond("AuthorizationReady", metav1.ConditionFalse, "store id is empty"),
			},
			wantWait: "waiting for AuthorizationReady (store id is empty), IdentityReady",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := componentsready.New([]string{"WorkspaceSubroutine"}, []string{"AuthorizationReady"}, []string{"IdentityReady"})
			typ := tc.typ
			if typ == "" {
				typ = pmcorev1alpha1.AccountTypeAccount
			}
			acc := &pmcorev1alpha1.Account{
				Spec:   pmcorev1alpha1.AccountSpec{Type: typ},
				Status: pmcorev1alpha1.AccountStatus{Conditions: tc.conditions},
			}
			res, err := s.Process(t.Context(), acc)
			require.NoError(t, err)
			if tc.wantWait == "" {
				assert.True(t, res.IsContinue())
				return
			}
			assert.True(t, res.IsStopWithRequeue())
			assert.Equal(t, tc.wantWait, res.Message())
		})
	}
}

// TestProcessWithoutComponents: without anything configured, an Account
// waits for nothing it does not carry.
func TestProcessWithoutComponents(t *testing.T) {
	s := componentsready.New(nil, nil, nil)
	res, err := s.Process(t.Context(), &pmcorev1alpha1.Account{Spec: pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg}})
	require.NoError(t, err)
	assert.True(t, res.IsContinue())
}
