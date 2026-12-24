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

package fga

import (
	"context"
	"errors"
	"fmt"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.platform-mesh.io/golang-commons/fga/store"
)

// ErrStoreNotFound is returned when an OpenFGA store name cannot be resolved.
var ErrStoreNotFound = errors.New("store not found")

// IsStoreNotFound reports whether err indicates the org store no longer exists.
func IsStoreNotFound(err error) bool {
	if errors.Is(err, ErrStoreNotFound) {
		return true
	}
	if st, ok := status.FromError(err); ok && st.Code() == codes.Code(openfgav1.NotFoundErrorCode_store_id_not_found) {
		return true
	}
	return false
}

// StoreIDGetter should return the OpenFGA store ID for a store name.
type StoreIDGetter interface {
	Get(ctx context.Context, storeName string) (string, error)
}

// OpenFGAStoreIDGetter looks store IDs up in OpenFGA on every call. The IDs must
// not be cached: an organization re-created under the same name has a new store,
// and OpenFGA accepts writes to the deleted one.
type OpenFGAStoreIDGetter struct {
	fga openfgav1.OpenFGAServiceClient
}

func NewStoreIDGetter(fga openfgav1.OpenFGAServiceClient) *OpenFGAStoreIDGetter {
	return &OpenFGAStoreIDGetter{fga: fga}
}

// Get returns the store ID for the given store name.
func (g *OpenFGAStoreIDGetter) Get(ctx context.Context, storeName string) (string, error) {
	id, found, err := store.FindStoreIDByName(ctx, g.fga, storeName)
	if err != nil {
		return "", fmt.Errorf("listing stores in OpenFGA: %w", err)
	}
	if !found {
		return "", fmt.Errorf("store %q not found: %w", storeName, ErrStoreNotFound)
	}

	return id, nil
}

var _ StoreIDGetter = (*OpenFGAStoreIDGetter)(nil)
