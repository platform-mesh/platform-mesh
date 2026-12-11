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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestFinalizerReconcilerAddsFinalizerAndStops(t *testing.T) {
	provider := newProvider()
	provider.Finalizers = nil

	res, err := (&finalizerReconciler{}).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{finalizer}, provider.Finalizers)
	assert.Equal(t, result{stop: true}, res, "the finalizer is persisted before anything else is created")
}

func TestFinalizerReconcilerGoesOnWithFinalizer(t *testing.T) {
	provider := newProvider()

	res, err := (&finalizerReconciler{}).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{finalizer}, provider.Finalizers)
	assert.Equal(t, result{}, res)
}

func TestFinalizerReconcilerReplacesLegacyFinalizers(t *testing.T) {
	provider := newProvider()
	provider.Finalizers = append([]string{"other"}, legacyFinalizers...)

	res, err := (&finalizerReconciler{}).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{"other", finalizer}, provider.Finalizers)
	assert.Equal(t, result{stop: true}, res)
}

func TestFinalizerReconcilerRemovesFinalizersOnDeletion(t *testing.T) {
	provider := newProvider()
	provider.Finalizers = []string{finalizer, legacyFinalizers[0], "other"}
	provider.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	res, err := (&finalizerReconciler{}).reconcile(testContext(), nil, provider)
	require.NoError(t, err)

	assert.Equal(t, []string{"other"}, provider.Finalizers)
	assert.Equal(t, result{}, res)
}
