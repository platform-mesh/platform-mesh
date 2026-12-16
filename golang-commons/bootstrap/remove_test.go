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
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

var providersTypeRemoval = Removal{
	APIVersion:      "tenancy.kcp.io/v1alpha1",
	Kind:            "WorkspaceType",
	Workspace:       "root",
	Name:            "providers",
	KeepWhileTypeOf: []string{"root:providers"},
}

func TestRemove(t *testing.T) {
	providersType := &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "providers"}}
	providersWorkspace := func(typeName string) *kcptenancyv1alpha1.Workspace {
		return &kcptenancyv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: "providers"},
			Spec: kcptenancyv1alpha1.WorkspaceSpec{
				Type: &kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(typeName), Path: "root"},
			},
		}
	}

	for _, tc := range []struct {
		name     string
		objects  []ctrlruntimeclient.Object
		wantKept bool
	}{
		{
			name:     "kept while a workspace is of the type",
			objects:  []ctrlruntimeclient.Object{providersType, providersWorkspace("providers")},
			wantKept: true,
		},
		{
			name:    "deleted when the workspace is of another type",
			objects: []ctrlruntimeclient.Object{providersType, providersWorkspace("universal")},
		},
		{
			name:    "deleted when the workspace does not exist",
			objects: []ctrlruntimeclient.Object{providersType},
		},
		{
			name: "fine when the object is gone already",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
			// One client for every workspace: the objects are in "root".
			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()
			o := ApplyOptions{ClientFor: func(wsPath string) (ctrlruntimeclient.Client, error) {
				assert.Equal(t, "root", wsPath)
				return cl, nil
			}}

			require.NoError(t, Remove(t.Context(), []Removal{providersTypeRemoval}, o))

			err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "providers"}, &kcptenancyv1alpha1.WorkspaceType{})
			if tc.wantKept {
				assert.NoError(t, err)
			} else {
				assert.True(t, apierrors.IsNotFound(err), "WorkspaceType should be gone, got %v", err)
			}
		})
	}
}

func TestRemoveSupersededSchemas(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcpapisv1alpha1.AddToScheme(scheme))
	require.NoError(t, kcpapisv1alpha2.AddToScheme(scheme))

	at := func(day int) metav1.Time { return metav1.NewTime(time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)) }
	schema := func(name string, created metav1.Time) *kcpapisv1alpha1.APIResourceSchema {
		return &kcpapisv1alpha1.APIResourceSchema{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: created}}
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&kcpapisv1alpha2.APIExport{
			ObjectMeta: metav1.ObjectMeta{Name: "core.platform-mesh.io"},
			Spec: kcpapisv1alpha2.APIExportSpec{Resources: []kcpapisv1alpha2.ResourceSchema{
				{Group: "core.platform-mesh.io", Name: "stores", Schema: "v261210-bbbb.stores.core.platform-mesh.io"},
			}},
		},
		// Replaced by the served version: removed.
		schema("v261110-aaaa.stores.core.platform-mesh.io", at(1)),
		// Served.
		schema("v261210-bbbb.stores.core.platform-mesh.io", at(10)),
		// Newer than the served version, its export has not moved on yet.
		schema("v261215-cccc.stores.core.platform-mesh.io", at(15)),
		// No export serves any version of it.
		schema("v261101-dddd.orphans.core.platform-mesh.io", at(1)),
		// Not ours.
		schema("v261101-eeee.stores.example.com", at(1)),
	).Build()

	o := ApplyOptions{ClientFor: func(string) (ctrlruntimeclient.Client, error) { return cl, nil }}
	require.NoError(t, RemoveSupersededSchemas(t.Context(), SupersededSchemas{
		Workspace: "root:platform-mesh-system",
		Name:      regexp.MustCompile(`^v[0-9]{6}-[0-9a-f]+\.[a-z0-9-]+\.([a-z0-9-]+\.)*platform-mesh\.io$`),
	}, o))

	var left kcpapisv1alpha1.APIResourceSchemaList
	require.NoError(t, cl.List(t.Context(), &left))
	names := make([]string, 0, len(left.Items))
	for _, s := range left.Items {
		names = append(names, s.Name)
	}
	assert.ElementsMatch(t, []string{
		"v261210-bbbb.stores.core.platform-mesh.io",
		"v261215-cccc.stores.core.platform-mesh.io",
		"v261101-dddd.orphans.core.platform-mesh.io",
		"v261101-eeee.stores.example.com",
	}, names)
}
