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
	"errors"
	"fmt"
	"testing"

	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.platform-mesh.io/pm-openfga-operator/internal/subroutine/mocks"
)

func TestOpenFGAStoreIDGetter_Get(t *testing.T) {
	byName := mock.MatchedBy(func(req *openfgav1.ListStoresRequest) bool { return req.GetName() == "acme" })

	t.Run("returns the ID of the named store", func(t *testing.T) {
		client := mocks.NewMockOpenFGAServiceClient(t)
		client.EXPECT().ListStores(mock.Anything, byName).Return(&openfgav1.ListStoresResponse{
			Stores: []*openfgav1.Store{{Name: "acme", Id: "acme-id"}},
		}, nil).Once()

		id, err := NewStoreIDGetter(client).Get(t.Context(), "acme")
		require.NoError(t, err)
		assert.Equal(t, "acme-id", id)
	})

	t.Run("returns the new ID after the store was re-created", func(t *testing.T) {
		client := mocks.NewMockOpenFGAServiceClient(t)
		for _, id := range []string{"old-id", "new-id"} {
			client.EXPECT().ListStores(mock.Anything, byName).Return(&openfgav1.ListStoresResponse{
				Stores: []*openfgav1.Store{{Name: "acme", Id: id}},
			}, nil).Once()
		}
		getter := NewStoreIDGetter(client)

		id, err := getter.Get(t.Context(), "acme")
		require.NoError(t, err)
		assert.Equal(t, "old-id", id)

		id, err = getter.Get(t.Context(), "acme")
		require.NoError(t, err)
		assert.Equal(t, "new-id", id)
	})

	t.Run("returns ErrStoreNotFound when there is no such store", func(t *testing.T) {
		client := mocks.NewMockOpenFGAServiceClient(t)
		client.EXPECT().ListStores(mock.Anything, byName).Return(&openfgav1.ListStoresResponse{}, nil).Once()

		id, err := NewStoreIDGetter(client).Get(t.Context(), "acme")
		require.ErrorIs(t, err, ErrStoreNotFound)
		assert.ErrorContains(t, err, `store "acme" not found`)
		assert.Empty(t, id)
	})

	t.Run("an unreachable OpenFGA does not read as a missing store", func(t *testing.T) {
		client := mocks.NewMockOpenFGAServiceClient(t)
		client.EXPECT().ListStores(mock.Anything, byName).Return(nil, errors.New("connection refused")).Once()

		id, err := NewStoreIDGetter(client).Get(t.Context(), "acme")
		require.ErrorContains(t, err, "connection refused")
		assert.False(t, IsStoreNotFound(err))
		assert.Empty(t, id)
	})
}

func TestIsStoreNotFound(t *testing.T) {
	t.Run("sentinel error", func(t *testing.T) {
		assert.True(t, IsStoreNotFound(fmt.Errorf("store %q not found: %w", "myorg", ErrStoreNotFound)))
	})

	t.Run("grpc store_id_not_found", func(t *testing.T) {
		err := status.Error(codes.Code(openfgav1.NotFoundErrorCode_store_id_not_found), "not found")
		assert.True(t, IsStoreNotFound(err))
	})

	t.Run("unrelated error", func(t *testing.T) {
		assert.False(t, IsStoreNotFound(errors.New("connection refused")))
	})
}
