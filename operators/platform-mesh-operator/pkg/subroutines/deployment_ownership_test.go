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

package subroutines

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh-operator/pkg/ownership"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func deploymentOwnershipFixture(t *testing.T) (*runtime.Scheme, *pmcorev1alpha1.PlatformMesh) {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, pmcorev1alpha1.AddToScheme(scheme))
	return scheme, &pmcorev1alpha1.PlatformMesh{
		ObjectMeta: metav1.ObjectMeta{Name: "mesh", Namespace: "platform-mesh-system", UID: "mesh-uid"},
	}
}

func TestDeploymentCredentialOwnership(t *testing.T) {
	for _, tc := range []struct {
		name      string
		existing  bool
		generated bool
	}{
		{name: "new generated credential", generated: true},
		{name: "backfill retained generated credential", existing: true, generated: true},
		{name: "preserve supplied credential", existing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme, pm := deploymentOwnershipFixture(t)
			builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pm)
			if tc.existing {
				secret := credentialTestSecret("keycloak-admin", true)
				secret.UID = "existing-credential"
				secret.Annotations[argoSyncOptionsAnnotation] = "Prune=false"
				if tc.generated {
					secret.Labels = map[string]string{operatorCreatedLabel: "true"}
				}
				builder.WithObjects(secret)
			}
			raw := builder.Build()
			r := NewDeploymentSubroutine(raw, raw, nil, nil)
			ctx := ownership.WithOwner(credentialTestContext(t), pm, raw)
			vars := credentialTestVars(t, `keycloak: {operator: {enabled: true}}`)
			require.NoError(t, r.ensureInfraCredentials(ctx, pm, vars))
			secret := &corev1.Secret{}
			require.NoError(t, raw.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: pm.Namespace, Name: "keycloak-admin"}, secret))
			inv, err := ownership.Load(ctx, raw, pm)
			require.NoError(t, err)
			if tc.generated {
				require.Equal(t, string(pm.UID), secret.Labels[ownership.UIDLabel])
				require.Empty(t, secret.OwnerReferences, "credentials must remain available during foreground teardown")
				require.Len(t, inv.Entries, 1)
				require.Equal(t, "runtime", inv.Entries[0].Target)
				require.Equal(t, secret.Name, inv.Entries[0].Name)
			} else {
				require.Empty(t, secret.Labels[ownership.UIDLabel])
				require.Empty(t, secret.OwnerReferences)
				require.Empty(t, inv.Entries)
			}
			if tc.existing {
				require.Equal(t, credentialTestSecret(secret.Name, true).Data, secret.Data)
			}
			require.NoError(t, r.ensureInfraCredentials(ctx, pm, vars))
			again, err := ownership.Load(ctx, raw, pm)
			require.NoError(t, err)
			require.Equal(t, inv, again)
		})
	}
}

func TestDeploymentTemplateOwnershipRouting(t *testing.T) {
	for _, target := range []string{"runtime", "infra"} {
		t.Run(target, func(t *testing.T) {
			scheme, pm := deploymentOwnershipFixture(t)
			hooks := interceptor.Funcs{Patch: func(ctx context.Context, raw ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.PatchOption) error {
				if patch.Type() != types.ApplyPatchType {
					return raw.Patch(ctx, obj, patch, opts...)
				}
				existing := obj.DeepCopyObject().(ctrlruntimeclient.Object)
				if err := raw.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), existing); err != nil {
					if apierrors.IsNotFound(err) {
						return raw.Create(ctx, obj)
					}
					return err
				}
				obj.SetResourceVersion(existing.GetResourceVersion())
				return raw.Update(ctx, obj)
			}}
			rawRuntime := fake.NewClientBuilder().WithScheme(scheme).WithObjects(pm).WithInterceptorFuncs(hooks).Build()
			rawInfra := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(hooks).Build()
			r := NewDeploymentSubroutine(rawRuntime, rawInfra, nil, nil)
			r.gotemplates = fstest.MapFS{
				"templates/resource.yaml": &fstest.MapFile{Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: managed-config\n  namespace: {{ .namespace }}\ndata:\n  setting: configured\n")},
			}
			cl, raw := r.clientRuntime, ctrlruntimeclient.Client(rawRuntime)
			if target == "infra" {
				cl, raw = r.clientInfra, rawInfra
			}
			ctx := ownership.WithOwner(t.Context(), pm, rawRuntime)
			require.NoError(t, r.renderAndApplyTemplates(ctx, "templates", map[string]any{"namespace": pm.Namespace}, cl, testLogger(t), target, nil, nil))
			obj := &corev1.ConfigMap{}
			require.NoError(t, raw.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: pm.Namespace, Name: "managed-config"}, obj))
			require.Equal(t, string(pm.UID), obj.Labels[ownership.UIDLabel])
			require.Empty(t, obj.OwnerReferences, "explicit cleanup controls deletion order")
			inv, err := ownership.Load(ctx, rawRuntime, pm)
			require.NoError(t, err)
			require.Len(t, inv.Entries, 1)
			require.Equal(t, target, inv.Entries[0].Target)
			require.Equal(t, obj.Name, inv.Entries[0].Name)
		})
	}
}

func TestPruneHelmReleasesPreservesOtherPlatformMeshes(t *testing.T) {
	_, pm := deploymentOwnershipFixture(t)
	objects := make([]ctrlruntimeclient.Object, 0, 4)
	for name, uid := range map[string]string{"selected": string(pm.UID), "disabled": string(pm.UID), "other-mesh": "other-uid", "legacy": ""} {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion("helm.toolkit.fluxcd.io/v2")
		obj.SetKind("HelmRelease")
		obj.SetName(name)
		obj.SetNamespace(pm.Namespace)
		obj.SetLabels(map[string]string{operatorCreatedLabel: "true", ownership.UIDLabel: uid})
		objects = append(objects, obj)
	}
	cl := fake.NewClientBuilder().WithObjects(objects...).Build()
	ctx := ownership.WithOwner(t.Context(), pm, cl)
	require.NoError(t, pruneHelmReleases(ctx, cl, pm.Namespace, map[string]struct{}{helmReleaseKey(pm.Namespace, "selected"): {}}, pm.Namespace, nil, testLogger(t)))
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion("helm.toolkit.fluxcd.io/v2")
	list.SetKind("HelmReleaseList")
	require.NoError(t, cl.List(ctx, list))
	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.GetName())
	}
	require.ElementsMatch(t, []string{"selected", "other-mesh", "legacy"}, names)
}
