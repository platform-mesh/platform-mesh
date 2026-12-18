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

// Package componentsready holds an Account back from Ready until the
// components that work for it say they are done.
//
// A subroutine that only reads conditions others wrote looks odd; the
// multi-writer Account forces it. Several operators write to an Account:
// the account-operator, and the components (the pm-openfga-operator, the
// pm-keycloak-operator), each with a finalizer and one condition of its own.
// Ready is computed by the account-operator's lifecycle from the results of
// its own subroutines, so the only way for Ready to wait for the components
// is to be one of those subroutines. The alternatives are worse:
//
//   - A separate reconciler that writes Ready would be a second writer of
//     the same condition: the lifecycle sets it True when its subroutines are
//     done, the other sets it back to False while a component is pending, and
//     they flap.
//   - A separate reconciler that writes an aggregate condition of its own
//     does not gate Ready, so every consumer would have to check two
//     conditions.
//   - No gate at all leaves Ready meaning "the account-operator is done",
//     and every consumer (portal, gateway, CLI, tests) would have to know
//     which component conditions matter and which components are switched
//     on.
//
// So Ready means "the Account can be used", and this subroutine is the one
// place that knows what that takes beyond the account-operator: which
// conditions to expect is its configuration
// (config.ComponentsReadySubroutineConfig).
package componentsready

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/subroutines"
	"go.platform-mesh.io/subroutines/conditions"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

var _ subroutines.Processor = (*Subroutine)(nil)

const Name = "ComponentsReadySubroutine"

// requeue is a fallback: a component that sets its condition triggers a
// reconcile of the Account anyway.
const requeue = 30 * time.Second

// Subroutine waits until the components that work for the Account
// (the pm-openfga-operator, the pm-keycloak-operator) are done with it. Each
// sets one condition, such as AuthorizationReady.
//
// The conditions that are expected are configured, because the Account
// itself does not tell which components are deployed: one that is down, or
// has not seen the Account yet, has set nothing, and the Account would be
// Ready without it. Any other condition on the Account that the
// account-operator does not set itself is waited for as well, so a component
// nobody configured still holds the Account back once it has reported.
type Subroutine struct {
	// own are the conditions the account-operator sets: those of its
	// subroutines and Ready.
	own []string
	// expected are waited for on every Account, expectedOrg on organizations
	// besides.
	expected, expectedOrg []string
}

// New returns the Subroutine; subroutineNames are the names of the other
// subroutines of the Account controller. The conditions expected are waited
// for on every Account and expectedOrg on organizations besides, also while
// they are not set.
func New(subroutineNames, expected, expectedOrg []string) *Subroutine {
	own := append(slices.Clone(subroutineNames), Name, conditions.ReadyCondition)
	return &Subroutine{own: own, expected: slices.Clone(expected), expectedOrg: slices.Clone(expectedOrg)}
}

func (s *Subroutine) GetName() string { return Name }

func (s *Subroutine) Process(_ context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	var waiting []string
	for _, c := range account.Status.Conditions {
		if slices.Contains(s.own, c.Type) || c.Status == metav1.ConditionTrue {
			continue
		}
		msg := c.Type
		if c.Message != "" {
			msg = fmt.Sprintf("%s (%s)", c.Type, c.Message)
		}
		waiting = append(waiting, msg)
	}
	expected := s.expected
	if account.Spec.Type == pmcorev1alpha1.AccountTypeOrg {
		expected = slices.Concat(expected, s.expectedOrg)
	}
	for _, typ := range expected {
		if meta.FindStatusCondition(account.Status.Conditions, typ) == nil {
			waiting = append(waiting, typ+" (not reported yet)")
		}
	}
	if len(waiting) > 0 {
		sort.Strings(waiting)
		return subroutines.StopWithRequeue(requeue, "waiting for "+strings.Join(slices.Compact(waiting), ", ")), nil
	}
	return subroutines.OK(), nil
}
