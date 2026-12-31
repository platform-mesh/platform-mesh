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

package context

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKCPContext(t *testing.T) {
	ctx := context.Background()

	// Test setting and getting kcp context
	kcpCtx := KCPContext{
		IDMTenant:        "test-tenant",
		OrganizationName: "test-org",
	}

	// Set kcp context
	ctxWithKCP := SetKCPContext(ctx, kcpCtx)

	// Get kcp context
	retrievedKCP, err := GetKCPContext(ctxWithKCP)
	require.NoError(t, err)
	assert.Equal(t, kcpCtx.IDMTenant, retrievedKCP.IDMTenant)
	assert.Equal(t, kcpCtx.OrganizationName, retrievedKCP.OrganizationName)

	// Test getting kcp context from empty context
	_, err = GetKCPContext(ctx)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "kcp user context not found in context")
}
