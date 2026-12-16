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

package accountworkspace

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestGet(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcpcorev1alpha1.AddToScheme(scheme))
	require.NoError(t, kcptenancyv1alpha1.AddToScheme(scheme))
	parentLC := &kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{
		Name:        kcpcorev1alpha1.LogicalClusterName,
		Annotations: map[string]string{kcpcore.LogicalClusterPathAnnotationKey: "root:orgs:acme"},
	}}

	for _, tc := range []struct {
		name    string
		objects []ctrlruntimeclient.Object
		want    Workspace
	}{
		{
			name:    "no workspace yet",
			objects: []ctrlruntimeclient.Object{parentLC},
		},
		{
			name: "scheduled, not Ready",
			objects: []ctrlruntimeclient.Object{parentLC, &kcptenancyv1alpha1.Workspace{
				ObjectMeta: metav1.ObjectMeta{Name: "team", UID: "ws-uid"},
				Spec:       kcptenancyv1alpha1.WorkspaceSpec{Cluster: "abc"},
				Status:     kcptenancyv1alpha1.WorkspaceStatus{Phase: kcpcorev1alpha1.LogicalClusterPhaseInitializing},
			}},
			want: Workspace{Exists: true, Cluster: "abc"},
		},
		{
			name: "Ready",
			objects: []ctrlruntimeclient.Object{parentLC, &kcptenancyv1alpha1.Workspace{
				ObjectMeta: metav1.ObjectMeta{Name: "team", UID: "ws-uid"},
				Spec:       kcptenancyv1alpha1.WorkspaceSpec{Cluster: "abc"},
				Status:     kcptenancyv1alpha1.WorkspaceStatus{Phase: kcpcorev1alpha1.LogicalClusterPhaseReady},
			}},
			want: Workspace{Exists: true, Cluster: "abc", Ready: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()
			got, err := Get(t.Context(), cl, "parent-id", "team")
			require.NoError(t, err)
			assert.Equal(t, tc.want.Exists, got.Exists)
			assert.Equal(t, tc.want.Cluster, got.Cluster)
			assert.Equal(t, tc.want.Ready, got.Ready)

			lc := got.LogicalCluster
			assert.Equal(t, "root:orgs:acme:team", lc.Annotations[kcpcore.LogicalClusterPathAnnotationKey])
			assert.Equal(t, "parent-id", lc.Spec.Owner.Cluster)
			assert.Equal(t, "team", lc.Spec.Owner.Name)
			assert.Equal(t, tc.want.Cluster, logicalcluster.From(lc))
		})
	}
}

func TestGetNeedsParentPath(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, kcpcorev1alpha1.AddToScheme(scheme))
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&kcpcorev1alpha1.LogicalCluster{ObjectMeta: metav1.ObjectMeta{Name: kcpcorev1alpha1.LogicalClusterName}}).Build()
	_, err := Get(t.Context(), cl, "parent-id", "team")
	require.ErrorContains(t, err, kcpcore.LogicalClusterPathAnnotationKey)
}
