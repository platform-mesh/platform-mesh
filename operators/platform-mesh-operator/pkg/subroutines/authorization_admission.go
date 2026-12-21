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

package subroutines

import (
	"context"
	"fmt"
	"strings"
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	accountFenceName        = "platform-mesh-authorization-migration"
	accountFenceOwner       = pmauthorization.GroupName + "/migration-owner"
	accountFenceObserved    = pmauthorization.GroupName + "/admission-observed"
	accountFenceMessage     = "authorization migration is pausing Account lifecycle changes"
	accountRequestDrainTime = time.Minute // kcp's request timeout for mutating API calls
)

func accountFenceObjects(instance *pmcorev1alpha1.PlatformMesh) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	metadata := func() metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: accountFenceName, Labels: map[string]string{accountFenceOwner: string(instance.UID)}}
	}
	policy := &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metadata(),
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: ptr.To(admissionregistrationv1.Fail),
			MatchConstraints: &admissionregistrationv1.MatchResources{
				ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
					RuleWithOperations: admissionregistrationv1.RuleWithOperations{
						Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update, admissionregistrationv1.Delete},
						Rule: admissionregistrationv1.Rule{
							APIGroups: []string{pmcorev1alpha1.GroupName}, APIVersions: []string{"*"}, Resources: []string{"accounts"},
						},
					},
				}},
			},
			Validations: []admissionregistrationv1.Validation{{
				Expression: "request.operation == 'UPDATE' && object.spec == oldObject.spec",
				Message:    accountFenceMessage,
			}},
		},
	}
	binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metadata(),
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName: policy.Name, ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
		},
	}
	return policy, binding
}

func (r *DeploymentSubroutine) accountAdmissionClient(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh) (ctrlruntimeclient.Client, error) {
	cfg, err := buildKubeconfig(ctx, r.clientRuntime, getExternalKcpHost(instance, r.cfgOperator))
	if err != nil {
		return nil, err
	}
	return (&Helper{}).NewKcpClient(cfg, "root:platform-mesh-system")
}

func ensureAccountFenceObject(ctx context.Context, c ctrlruntimeclient.Client, desired ctrlruntimeclient.Object) error {
	if err := c.Create(ctx, desired); err == nil {
		return nil
	} else if !apierrors.IsAlreadyExists(err) {
		return err
	}
	owner := desired.GetLabels()[accountFenceOwner]
	if err := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(desired), desired); err != nil {
		return err
	}
	if desired.GetLabels()[accountFenceOwner] != owner || !desired.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("account migration admission object %q belongs to a different rollout or is deleting", desired.GetName())
	}
	return nil
}

func observeAccountFence(ctx context.Context, system ctrlruntimeclient.Client, instance *pmcorev1alpha1.PlatformMesh, inventory *authorizationInventory, now time.Time) (bool, error) {
	policy, binding := accountFenceObjects(instance)
	if err := ensureAccountFenceObject(ctx, system, policy); err != nil {
		return false, err
	}
	if err := ensureAccountFenceObject(ctx, system, binding); err != nil {
		return false, err
	}
	// kcp evaluates policies in the Account API publisher. Probe the actual
	// consuming workspaces so we can detect a shard that has not observed it.
	if err := probeAccountFence(ctx, inventory.orgs, pmcorev1alpha1.AccountTypeOrg); err != nil {
		return false, err
	}
	for _, account := range inventory.accounts {
		if err := probeAccountFence(ctx, account.child, pmcorev1alpha1.AccountTypeAccount); err != nil {
			return false, fmt.Errorf("checking Account admission in %s: %w", account.info.Path, err)
		}
	}
	observed, err := time.Parse(time.RFC3339Nano, binding.Annotations[accountFenceObserved])
	if err == nil {
		return !now.Before(observed.Add(accountRequestDrainTime)), nil
	}
	before := binding.DeepCopy()
	annotations := binding.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[accountFenceObserved] = now.UTC().Format(time.RFC3339Nano)
	binding.SetAnnotations(annotations)
	patch := ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})
	return false, system.Patch(ctx, binding, patch)
}

func probeAccountFence(ctx context.Context, c ctrlruntimeclient.Client, accountType pmcorev1alpha1.AccountType) error {
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "authorization-migration-probe-"},
		Spec:       pmcorev1alpha1.AccountSpec{Type: accountType},
	}
	err := c.Create(ctx, account, ctrlruntimeclient.DryRunAll)
	if err != nil && (apierrors.IsForbidden(err) || apierrors.IsInvalid(err)) && strings.Contains(err.Error(), accountFenceMessage) {
		return nil
	}
	if err == nil {
		return fmt.Errorf("waiting for kcp to enforce the Account migration admission policy")
	}
	return fmt.Errorf("checking Account migration admission policy: %w", err)
}

func (r *DeploymentSubroutine) removeAccountFence(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh) error {
	c, err := r.accountAdmissionClient(ctx, instance)
	if err != nil {
		return err
	}
	return deleteAccountFence(ctx, c, instance)
}

func deleteAccountFence(ctx context.Context, c ctrlruntimeclient.Client, instance *pmcorev1alpha1.PlatformMesh) error {
	policy, binding := accountFenceObjects(instance)
	for _, obj := range []ctrlruntimeclient.Object{binding, policy} {
		if err := c.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), obj); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return err
		}
		if obj.GetLabels()[accountFenceOwner] != string(instance.UID) {
			return fmt.Errorf("account migration admission object %q belongs to a different rollout", obj.GetName())
		}
		uid := obj.GetUID()
		if err := c.Delete(ctx, obj, ctrlruntimeclient.Preconditions{UID: &uid}); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}
