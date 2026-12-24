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

package tenantconnection

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFinalizerReconcilerAddsFinalizerAndStops(t *testing.T) {
	tenantConn := newTenantConnection()
	tenantConn.Finalizers = nil

	res, err := (&finalizerReconciler{}).reconcile(context.Background(), tenantConn, nil)
	require.NoError(t, err)

	assert.Equal(t, []string{Finalizer}, tenantConn.Finalizers)
	assert.Equal(t, result{stop: true}, res, "the finalizer is persisted before anything else happens")
}

func TestFinalizerReconcilerGoesOnWithFinalizer(t *testing.T) {
	tenantConn := newTenantConnection()

	res, err := (&finalizerReconciler{}).reconcile(context.Background(), tenantConn, nil)
	require.NoError(t, err)

	assert.Equal(t, []string{Finalizer}, tenantConn.Finalizers)
	assert.Equal(t, result{}, res)
}

func TestFinalizerReconcilerRemovesFinalizerOnDeletion(t *testing.T) {
	tenantConn := newTenantConnection()
	tenantConn.Finalizers = []string{Finalizer, "other"}
	markDeleted(tenantConn)

	res, err := (&finalizerReconciler{}).reconcile(context.Background(), tenantConn, nil)
	require.NoError(t, err)

	assert.Equal(t, []string{"other"}, tenantConn.Finalizers)
	assert.Equal(t, result{}, res)
}
