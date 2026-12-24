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

	"go.platform-mesh.io/golang-commons/errors"
)

// contextKey is a private type for context keys to avoid collisions
type contextKey string

// kcpContextKey is the key for storing kcp user context.
const kcpContextKey contextKey = "KCPContext"

// KCPContext holds kcp-related user information
type KCPContext struct {
	IDMTenant        string
	OrganizationName string
}

// SetKCPContext stores kcp context information in the request context
func SetKCPContext(ctx context.Context, kcpCtx KCPContext) context.Context {
	return context.WithValue(ctx, kcpContextKey, kcpCtx)
}

// GetKCPContext retrieves kcp context information from the request context
func GetKCPContext(ctx context.Context) (KCPContext, error) {
	val := ctx.Value(kcpContextKey)
	if val == nil {
		return KCPContext{}, errors.New("kcp user context not found in context")
	}

	kcpCtx, ok := val.(KCPContext)
	if !ok {
		return KCPContext{}, errors.New("invalid kcp user context type")
	}

	return kcpCtx, nil
}
