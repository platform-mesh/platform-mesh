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

package resolver

import (
	"context"
	"testing"

	"github.com/graphql-go/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// createItemFake records Create calls. For an access review it answers like
// the API server: it allows the request when the verb is "get".
type createItemFake struct {
	ctrlruntimeclient.WithWatch
	created []*unstructured.Unstructured
}

func (f *createItemFake) Create(_ context.Context, obj ctrlruntimeclient.Object, _ ...ctrlruntimeclient.CreateOption) error {
	u := obj.(*unstructured.Unstructured)
	if u.GetKind() == "SelfSubjectAccessReview" {
		verb, _, _ := unstructured.NestedString(u.Object, "spec", "resourceAttributes", "verb")
		if err := unstructured.SetNestedField(u.Object, verb == "get", "status", "allowed"); err != nil {
			return err
		}
	}
	f.created = append(f.created, u.DeepCopy())
	return nil
}

func TestCreateItem_RequiredName(t *testing.T) {
	ssar := schema.GroupVersionKind{Group: "authorization.k8s.io", Version: "v1", Kind: "SelfSubjectAccessReview"}
	configMap := schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}

	reviewOf := func(verb string) map[string]any {
		return map[string]any{
			"spec": map[string]any{
				"resourceAttributes": map[string]any{
					"namespace": "sample-space",
					"verb":      verb,
					"group":     "sample.example",
					"resource":  "widgets",
					"name":      "sample-widget",
				},
			},
		}
	}

	tests := []struct {
		name        string
		gvk         schema.GroupVersionKind
		scope       apiextensionsv1.ResourceScope
		args        map[string]any
		wantErr     string
		wantAllowed *bool
	}{
		{
			name:        "unnamed SelfSubjectAccessReview is allowed",
			gvk:         ssar,
			scope:       apiextensionsv1.ClusterScoped,
			args:        map[string]any{ObjectArg: reviewOf("get")},
			wantAllowed: ptr.To(true),
		},
		{
			name:        "unnamed SelfSubjectAccessReview is denied",
			gvk:         ssar,
			scope:       apiextensionsv1.ClusterScoped,
			args:        map[string]any{ObjectArg: reviewOf("delete")},
			wantAllowed: ptr.To(false),
		},
		{
			name:    "unnamed ConfigMap is rejected",
			gvk:     configMap,
			scope:   apiextensionsv1.NamespaceScoped,
			args:    map[string]any{NamespaceArg: "default", ObjectArg: map[string]any{"data": map[string]any{"k": "v"}}},
			wantErr: "object metadata.name or metadata.generateName is required",
		},
		{
			name:  "named ConfigMap is created",
			gvk:   configMap,
			scope: apiextensionsv1.NamespaceScoped,
			args:  map[string]any{NamespaceArg: "default", ObjectArg: map[string]any{"metadata": map[string]any{"name": "cm"}}},
		},
		{
			name:  "ConfigMap with generateName is created",
			gvk:   configMap,
			scope: apiextensionsv1.NamespaceScoped,
			args:  map[string]any{NamespaceArg: "default", ObjectArg: map[string]any{"metadata": map[string]any{"generateName": "cm-"}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fk := &createItemFake{}
			result, err := New(fk, nil).CreateItem(tt.gvk, tt.scope)(graphql.ResolveParams{
				Context: t.Context(),
				Args:    tt.args,
			})
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Empty(t, fk.created, "the object must not reach the API server")
				return
			}
			require.NoError(t, err)
			require.Len(t, fk.created, 1)
			if tt.wantAllowed != nil {
				allowed, found, err := unstructured.NestedBool(result.(map[string]any), "status", "allowed")
				require.NoError(t, err)
				require.True(t, found)
				assert.Equal(t, *tt.wantAllowed, allowed)
			}
		})
	}
}
