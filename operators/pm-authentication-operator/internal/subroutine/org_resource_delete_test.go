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

package subroutine

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestDeleteOrgResource_NotFound(t *testing.T) {
	t.Parallel()

	cl := newOrgResourceFakeClient(t)
	pending, err := deleteOrgResource(context.Background(), cl, &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{}, "missing")

	require.NoError(t, err)
	assert.False(t, pending)
}

func TestDeleteOrgResource_IssuesDelete(t *testing.T) {
	t.Parallel()

	cl := newOrgResourceFakeClient(t, orgWorkspaceAuthConfigurationWithFinalizer("acme"))
	pending, err := deleteOrgResource(context.Background(), cl, &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{}, "acme")

	require.NoError(t, err)
	assert.True(t, pending)

	var idp kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration
	requireDeleting(t, cl, &idp, "acme")
}

func TestDeleteOrgResource_PendingWhileDeleting(t *testing.T) {
	t.Parallel()

	now := metav1.Now()
	idp := orgWorkspaceAuthConfigurationWithFinalizer("acme")
	idp.DeletionTimestamp = &now
	cl := newOrgResourceFakeClient(t, idp)

	pending, err := deleteOrgResource(context.Background(), cl, &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{}, "acme")

	require.NoError(t, err)
	assert.True(t, pending)
}

func TestDeleteOrgResource_Errors(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	cases := map[string]interceptor.Funcs{
		"get fails": {
			Get: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectKey, ctrlruntimeclient.Object, ...ctrlruntimeclient.GetOption) error {
				return boom
			},
		},
		"delete fails": {
			Delete: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.DeleteOption) error {
				return boom
			},
		},
	}
	for name, funcs := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			base, ok := newOrgResourceFakeClient(t, orgWorkspaceAuthConfiguration("acme")).(ctrlruntimeclient.WithWatch)
			require.True(t, ok)
			cl := interceptor.NewClient(base, funcs)

			pending, err := deleteOrgResource(context.Background(), cl, &kcptenancyv1alpha1.WorkspaceAuthenticationConfiguration{}, "acme")

			require.ErrorIs(t, err, boom)
			assert.False(t, pending)
		})
	}
}
