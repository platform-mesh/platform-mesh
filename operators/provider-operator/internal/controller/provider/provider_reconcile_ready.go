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
	"fmt"
	"strings"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// readyDependencies are the conditions Ready summarizes.
var readyDependencies = []string{
	pmprovidersv1alpha1.ProviderConditionWorkspaceReady,
	pmprovidersv1alpha1.ProviderConditionKubeconfigReady,
}

// updateReadyCondition summarizes the other conditions into Ready and the phase, and
// records the reconciled generation. It runs after the reconcilers, also when one of
// them stopped or failed.
func updateReadyCondition(provider *pmprovidersv1alpha1.Provider) {
	provider.Status.ObservedGeneration = provider.Generation

	if !provider.DeletionTimestamp.IsZero() {
		provider.Status.Phase = pmprovidersv1alpha1.ProviderPhaseDeleting
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderDeletingReason, "Provider is being deleted")
		return
	}

	// The phase names the first step that is not done yet.
	workspaceReady := apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionWorkspaceReady)
	switch {
	case workspaceReady == nil:
		provider.Status.Phase = pmprovidersv1alpha1.ProviderPhasePending
	case workspaceReady.Status != metav1.ConditionTrue:
		provider.Status.Phase = pmprovidersv1alpha1.ProviderPhaseProvisioningWorkspace
	case !apimeta.IsStatusConditionTrue(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionKubeconfigReady):
		provider.Status.Phase = pmprovidersv1alpha1.ProviderPhaseProvisioningKubeconfig
	default:
		provider.Status.Phase = pmprovidersv1alpha1.ProviderPhaseReady
	}

	var notReady []string
	for _, condType := range readyDependencies {
		c := apimeta.FindStatusCondition(provider.Status.Conditions, condType)
		switch {
		case c == nil:
			notReady = append(notReady, fmt.Sprintf("%s: not reconciled yet", condType))
		case c.Status != metav1.ConditionTrue:
			notReady = append(notReady, fmt.Sprintf("%s: %s", condType, c.Message))
		}
	}
	if len(notReady) > 0 {
		setCondition(provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse,
			pmprovidersv1alpha1.ProviderNotReadyReason, strings.Join(notReady, "; "))
		return
	}
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionTrue,
		pmprovidersv1alpha1.ProviderReadyReason, "Provider workspace and kubeconfig are ready")
}
