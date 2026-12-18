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

package connection

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestFinalizerReconcilerAddsFinalizerAndStops(t *testing.T) {
	conn := newFixture(t, "https://provider.example").conn

	res, err := (&finalizerReconciler{}).reconcile(context.Background(), nil, conn)
	require.NoError(t, err)

	assert.Equal(t, []string{finalizer}, conn.Finalizers)
	assert.Equal(t, result{stop: true, requeueAfter: time.Second}, res)
}

func TestFinalizerReconcilerGoesOnWithFinalizer(t *testing.T) {
	conn := newFixture(t, "https://provider.example").conn
	conn.Finalizers = []string{finalizer}

	res, err := (&finalizerReconciler{}).reconcile(context.Background(), nil, conn)
	require.NoError(t, err)

	assert.Equal(t, []string{finalizer}, conn.Finalizers)
	assert.Equal(t, result{}, res)
}

func TestFinalizerReconcilerRemovesFinalizerOnDeletion(t *testing.T) {
	conn := newFixture(t, "https://provider.example").conn
	conn.Finalizers = []string{finalizer, "other"}
	conn.DeletionTimestamp = &metav1.Time{Time: time.Now()}

	res, err := (&finalizerReconciler{}).reconcile(context.Background(), nil, conn)
	require.NoError(t, err)

	assert.Equal(t, []string{"other"}, conn.Finalizers)
	assert.Equal(t, result{}, res)
}
