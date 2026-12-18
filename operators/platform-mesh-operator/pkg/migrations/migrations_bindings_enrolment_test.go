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

package migrations

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func bindingsExport() *unstructured.Unstructured {
	export := &unstructured.Unstructured{}
	export.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIExport"})
	export.SetName(pmcorev1alpha1.BindingsExportName)
	return export
}

func apiBinding(name, export, path string) *unstructured.Unstructured {
	binding := &unstructured.Unstructured{}
	binding.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIBinding"})
	binding.SetName(name)
	_ = unstructured.SetNestedMap(binding.Object, map[string]any{"name": export, "path": path}, "spec", "reference", "export")
	return binding
}

// apiBindings returns the APIBindings of the workspace of cl by name.
func apiBindings(t *testing.T, cl ctrlruntimeclient.Client) map[string]unstructured.Unstructured {
	t.Helper()
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(schema.GroupVersionKind{Group: "apis.kcp.io", Version: "v1alpha2", Kind: "APIBindingList"})
	require.NoError(t, cl.List(t.Context(), list))
	out := map[string]unstructured.Unstructured{}
	for _, item := range list.Items {
		out[item.GetName()] = item
	}
	return out
}

// assertEnrolled checks the workspace of cl binds bindings.core.platform-mesh.io
// with both claims of the export accepted.
func assertEnrolled(t *testing.T, cl ctrlruntimeclient.Client) {
	t.Helper()
	binding, ok := apiBindings(t, cl)[pmcorev1alpha1.BindingsExportName]
	if !assert.True(t, ok, "no %s APIBinding", pmcorev1alpha1.BindingsExportName) {
		return
	}
	assert.True(t, bindsExport(&binding, pmcorev1alpha1.BindingsExportName))
	claims, _, _ := unstructured.NestedSlice(binding.Object, "spec", "permissionClaims")
	assert.Equal(t, []any{
		map[string]any{
			"group": "apis.kcp.io", "resource": "apibindings", "state": "Accepted",
			"selector": map[string]any{"matchAll": true}, "verbs": []any{"*"},
		},
		map[string]any{
			"group": "core.kcp.io", "resource": "logicalclusters", "state": "Accepted",
			"selector": map[string]any{"matchAll": true}, "verbs": []any{"get", "list", "watch"},
		},
	}, claims)
}

func TestBindingsEnrolment_Run(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(t.Context(), keys.LoggerCtxKey, testLogger(t))
	run := func(helper *mocks.KcpHelper) error {
		return bindingsEnrolment{}.Run(ctx, Deps{KcpHelper: helper, Config: &rest.Config{}, Instance: &pmcorev1alpha1.PlatformMesh{}})
	}

	t.Run("is the last step", func(t *testing.T) {
		t.Parallel()
		steps := New().steps
		assert.Equal(t, "bindings-enrolment", steps[len(steps)-1].Name())
	})

	t.Run("does nothing without the export", func(t *testing.T) {
		t.Parallel()
		helper := new(mocks.KcpHelper)
		helper.EXPECT().NewKcpClient(mock.Anything, platformMeshSystemPath).Return(keycloakMigrationClient(), nil)

		require.NoError(t, run(helper))
		helper.AssertNotCalled(t, "NewKcpClient", mock.Anything, orgsPath)
		helper.AssertNotCalled(t, "NewKcpClient", mock.Anything, providersPath)
	})

	t.Run("enrols organizations, nested accounts and providers", func(t *testing.T) {
		t.Parallel()
		initializing := &kcptenancyv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: "initializing"},
			Status:     kcptenancyv1alpha1.WorkspaceStatus{Phase: kcpcorev1alpha1.LogicalClusterPhaseInitializing},
		}
		deleting := readyWorkspace("deleting")
		deleting.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
		deleting.Finalizers = []string{"test/hold"}

		orgs := keycloakMigrationClient(readyWorkspace("acme"), initializing, deleting)
		org := keycloakMigrationClient(readyWorkspace("team"))
		account := keycloakMigrationClient(readyWorkspace("project"))
		nested := keycloakMigrationClient()
		providers := keycloakMigrationClient(readyWorkspace("httpbin"), readyWorkspace(providersSystemName))
		// A provider workspace below a provider is not walked.
		provider := keycloakMigrationClient(readyWorkspace("below"))
		system := keycloakMigrationClient()

		helper := new(mocks.KcpHelper)
		helper.EXPECT().NewKcpClient(mock.Anything, platformMeshSystemPath).Return(keycloakMigrationClient(bindingsExport()), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).Return(orgs, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme").Return(org, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme:team").Return(account, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme:team:project").Return(nested, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, providersPath).Return(providers, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:providers:httpbin").Return(provider, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:providers:system").Return(system, nil)

		require.NoError(t, run(helper))

		for _, cl := range []ctrlruntimeclient.Client{org, account, nested, provider, system} {
			assertEnrolled(t, cl)
		}
		// root:orgs and root:providers get their binding from the manifests.
		assert.Empty(t, apiBindings(t, orgs))
		assert.Empty(t, apiBindings(t, providers))
		helper.AssertNotCalled(t, "NewKcpClient", mock.Anything, "root:orgs:initializing")
		helper.AssertNotCalled(t, "NewKcpClient", mock.Anything, "root:orgs:deleting")
		helper.AssertNotCalled(t, "NewKcpClient", mock.Anything, "root:providers:httpbin:below")
	})

	t.Run("leaves a binding to the export alone, whatever its name", func(t *testing.T) {
		t.Parallel()
		// From the initializer or an administrator: other name, one claim
		// rejected. It is not the operator's to correct.
		existing := apiBinding("bindings-x7k2p", pmcorev1alpha1.BindingsExportName, platformMeshSystemPath)
		_ = unstructured.SetNestedSlice(existing.Object, []any{
			map[string]any{"group": "apis.kcp.io", "resource": "apibindings", "state": "Rejected"},
		}, "spec", "permissionClaims")

		writes := 0
		org := fake.NewClientBuilder().WithScheme(keycloakMigrationScheme()).WithObjects(existing).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
					writes++
					return cl.Create(ctx, obj, opts...)
				},
				Patch: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.PatchOption) error {
					writes++
					return cl.Patch(ctx, obj, patch, opts...)
				},
				Update: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.UpdateOption) error {
					writes++
					return cl.Update(ctx, obj, opts...)
				},
				Apply: func(ctx context.Context, cl ctrlruntimeclient.WithWatch, obj runtime.ApplyConfiguration, opts ...ctrlruntimeclient.ApplyOption) error {
					writes++
					return cl.Apply(ctx, obj, opts...)
				},
			}).Build()
		before := apiBindings(t, org)

		helper := new(mocks.KcpHelper)
		helper.EXPECT().NewKcpClient(mock.Anything, platformMeshSystemPath).Return(keycloakMigrationClient(bindingsExport()), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).Return(keycloakMigrationClient(readyWorkspace("acme")), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme").Return(org, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, providersPath).Return(keycloakMigrationClient(), nil)

		require.NoError(t, run(helper))

		assert.Zero(t, writes, "an enrolled workspace must not be written to")
		assert.Equal(t, before, apiBindings(t, org))
	})

	t.Run("a binding to an export of that name elsewhere does not count", func(t *testing.T) {
		t.Parallel()
		org := keycloakMigrationClient(apiBinding("other", pmcorev1alpha1.BindingsExportName, "root:elsewhere"))

		helper := new(mocks.KcpHelper)
		helper.EXPECT().NewKcpClient(mock.Anything, platformMeshSystemPath).Return(keycloakMigrationClient(bindingsExport()), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).Return(keycloakMigrationClient(readyWorkspace("acme")), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme").Return(org, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, providersPath).Return(keycloakMigrationClient(), nil)

		require.NoError(t, run(helper))
		assertEnrolled(t, org)
	})

	t.Run("carries on after a workspace that fails", func(t *testing.T) {
		t.Parallel()
		broken := fake.NewClientBuilder().WithScheme(keycloakMigrationScheme()).WithObjects(readyWorkspace("team")).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
					return errors.New("boom")
				},
			}).Build()
		account := keycloakMigrationClient()
		healthy := keycloakMigrationClient()
		provider := keycloakMigrationClient()

		helper := new(mocks.KcpHelper)
		helper.EXPECT().NewKcpClient(mock.Anything, platformMeshSystemPath).Return(keycloakMigrationClient(bindingsExport()), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).
			Return(keycloakMigrationClient(readyWorkspace("acme"), readyWorkspace("unreachable"), readyWorkspace("zeta")), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme").Return(broken, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme:team").Return(account, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:unreachable").Return(nil, errors.New("no client"))
		helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:zeta").Return(healthy, nil)
		helper.EXPECT().NewKcpClient(mock.Anything, providersPath).Return(keycloakMigrationClient(readyWorkspace("httpbin")), nil)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:providers:httpbin").Return(provider, nil)

		err := run(helper)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "root:orgs:acme")
		assert.Contains(t, err.Error(), "boom")
		assert.Contains(t, err.Error(), "root:orgs:unreachable")
		// The account below the organization that failed, the organization
		// after it and the providers are enrolled all the same.
		for _, cl := range []ctrlruntimeclient.Client{account, healthy, provider} {
			assertEnrolled(t, cl)
		}
	})
}
