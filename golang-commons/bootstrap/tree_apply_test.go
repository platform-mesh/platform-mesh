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

package bootstrap

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

const providersWorkspace = `apiVersion: tenancy.kcp.io/v1alpha1
kind: Workspace
metadata:
  name: providers
spec:
  type:
    name: universal
    path: root
`

// A Workspace that exists is left as it is: kcp does not allow changing its
// type, so applying a manifest that changed it must not fail.
func TestApplyFileLeavesExistingWorkspace(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
	existing := &kcptenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "providers"},
		Spec: kcptenancyv1alpha1.WorkspaceSpec{
			Type: &kcptenancyv1alpha1.WorkspaceTypeReference{Name: "providers", Path: "root"},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(existing).
		WithInterceptorFuncs(interceptorFailingApply(t)).Build()

	fsys := fstest.MapFS{"workspace-providers.yaml": file(providersWorkspace)}
	require.NoError(t, ApplyFile(t.Context(), fsys, "workspace-providers.yaml", RootWorkspace, cl, ApplyOptions{FieldOwner: "test"}))

	got := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "providers"}, got))
	assert.Equal(t, kcptenancyv1alpha1.WorkspaceTypeName("providers"), got.Spec.Type.Name)
}

// interceptorFailingApply fails the test on any Apply: kcp would reject it.
func interceptorFailingApply(t *testing.T) interceptor.Funcs {
	return interceptor.Funcs{
		Apply: func(_ context.Context, _ ctrlruntimeclient.WithWatch, _ runtime.ApplyConfiguration, _ ...ctrlruntimeclient.ApplyOption) error {
			t.Error("Apply must not be called for an existing Workspace")
			return nil
		},
	}
}
