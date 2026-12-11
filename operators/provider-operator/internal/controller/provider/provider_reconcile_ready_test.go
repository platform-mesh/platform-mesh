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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestUpdateReadyCondition(t *testing.T) {
	provider := newProvider()
	updateReadyCondition(provider)
	ready := apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
	assert.Equal(t, "WorkspaceReady: not reconciled yet; KubeconfigReady: not reconciled yet", ready.Message)

	setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderReadyReason, "ws ready")
	setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderKubeconfigPendingReason, "waiting for CA")
	updateReadyCondition(provider)
	ready = apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	assert.Equal(t, metav1.ConditionFalse, ready.Status)
	assert.Equal(t, "KubeconfigReady: waiting for CA", ready.Message)

	setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, metav1.ConditionTrue, pmprovidersv1alpha1.ProviderKubeconfigIssuedReason, "issued")
	updateReadyCondition(provider)
	ready = apimeta.FindStatusCondition(provider.Status.Conditions, pmprovidersv1alpha1.ProviderConditionReady)
	assert.Equal(t, metav1.ConditionTrue, ready.Status)
	assert.Equal(t, pmprovidersv1alpha1.ProviderReadyReason, ready.Reason)
	assert.Equal(t, provider.Generation, provider.Status.ObservedGeneration)
}

func TestUpdateReadyConditionOnDeletion(t *testing.T) {
	provider := newProvider()
	provider.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	updateReadyCondition(provider)

	requireCondition(t, provider, pmprovidersv1alpha1.ProviderConditionReady, metav1.ConditionFalse, pmprovidersv1alpha1.ProviderDeletingReason)
	assert.Equal(t, pmprovidersv1alpha1.ProviderPhaseDeleting, provider.Status.Phase)
}

func TestUpdateReadyConditionSetsPhase(t *testing.T) {
	cases := []struct {
		name       string
		workspace  metav1.ConditionStatus // "" for no WorkspaceReady condition
		kubeconfig metav1.ConditionStatus // "" for no KubeconfigReady condition
		want       string
	}{
		{name: "nothing reconciled", want: pmprovidersv1alpha1.ProviderPhasePending},
		{name: "workspace provisioning", workspace: metav1.ConditionFalse, want: pmprovidersv1alpha1.ProviderPhaseProvisioningWorkspace},
		{name: "kubeconfig pending", workspace: metav1.ConditionTrue, kubeconfig: metav1.ConditionFalse, want: pmprovidersv1alpha1.ProviderPhaseProvisioningKubeconfig},
		{name: "kubeconfig not reconciled", workspace: metav1.ConditionTrue, want: pmprovidersv1alpha1.ProviderPhaseProvisioningKubeconfig},
		{name: "ready", workspace: metav1.ConditionTrue, kubeconfig: metav1.ConditionTrue, want: pmprovidersv1alpha1.ProviderPhaseReady},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider := newProvider()
			// A phase found on the Provider does not count, e.g. one left behind by
			// platform-mesh-operator: the phase is recomputed from the conditions.
			provider.Status.Phase = pmprovidersv1alpha1.ProviderPhaseReady
			if tc.workspace != "" {
				setCondition(provider, pmprovidersv1alpha1.ProviderConditionWorkspaceReady, tc.workspace, "Test", "test")
			}
			if tc.kubeconfig != "" {
				setCondition(provider, pmprovidersv1alpha1.ProviderConditionKubeconfigReady, tc.kubeconfig, "Test", "test")
			}

			updateReadyCondition(provider)

			assert.Equal(t, tc.want, provider.Status.Phase)
		})
	}
}
