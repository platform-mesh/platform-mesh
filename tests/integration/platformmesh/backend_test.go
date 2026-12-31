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

// Package platformmesh tests the validation of the PlatformMesh CRD.
package platformmesh

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/fixtures"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
	"github.com/kcp-dev/sdk/apis/core"
)

// spec.authorization.backend can change until the operator records the backend
// in the status, and never after.
func TestAuthorizationBackendImmutable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env, err := kcp.Default(ctx)
	require.NoError(t, err)
	path, err := env.CreateWorkspace(ctx, core.RootCluster.Path().Join("platformmesh-").String(), kcptc.WaitForReachable())
	require.NoError(t, err)
	cl, err := ctrlruntimeclient.New(env.RESTConfig(path.String()), ctrlruntimeclient.Options{Scheme: scheme.New(t, pmcorev1alpha1.AddToScheme)})
	require.NoError(t, err)
	fixtures.ApplyFS(t, cl, os.DirFS("../../../charts/platform-mesh-operator-crds/crds"), "core.platform-mesh.io_platformmeshes.yaml")
	wait.CRDEstablished(t, cl, "platformmeshes.core.platform-mesh.io")

	unset := (*pmcorev1alpha1.Authorization)(nil)
	openfga := &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendOpenFGA}
	kube := &pmcorev1alpha1.Authorization{Backend: pmauthorization.BackendKube}

	for _, tc := range []struct {
		name      string
		installed *pmcorev1alpha1.Authorization
		allowed   []*pmcorev1alpha1.Authorization
		rejected  []*pmcorev1alpha1.Authorization
	}{
		{name: "default", installed: unset, allowed: []*pmcorev1alpha1.Authorization{openfga, unset}, rejected: []*pmcorev1alpha1.Authorization{kube}},
		{name: "openfga", installed: openfga, allowed: []*pmcorev1alpha1.Authorization{unset, openfga}, rejected: []*pmcorev1alpha1.Authorization{kube}},
		{name: "kube", installed: kube, allowed: []*pmcorev1alpha1.Authorization{kube}, rejected: []*pmcorev1alpha1.Authorization{openfga, unset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mesh := &pmcorev1alpha1.PlatformMesh{ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: "default"}}
			require.NoError(t, cl.Create(ctx, mesh))
			set := func(authorization *pmcorev1alpha1.Authorization) error {
				require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(mesh), mesh))
				mesh.Spec.Authorization = authorization
				return cl.Update(ctx, mesh)
			}
			for _, authorization := range []*pmcorev1alpha1.Authorization{kube, openfga, tc.installed} {
				require.NoError(t, set(authorization), "nothing is installed yet")
			}

			mesh.Status.Authorization = &pmcorev1alpha1.AuthorizationStatus{Backend: mesh.AuthorizationBackend()}
			require.NoError(t, cl.Status().Update(ctx, mesh))
			for _, authorization := range tc.allowed {
				require.NoError(t, set(authorization))
			}
			for _, authorization := range tc.rejected {
				err := set(authorization)
				require.True(t, apierrors.IsInvalid(err), "got %v", err)
				require.ErrorContains(t, err, "spec.authorization.backend is immutable")
			}

			require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(mesh), mesh))
			mesh.Labels = map[string]string{"edited": "true"}
			require.NoError(t, cl.Update(ctx, mesh), "other fields stay editable")
		})
	}
}
