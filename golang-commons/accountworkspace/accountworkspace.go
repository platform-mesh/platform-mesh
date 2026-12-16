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

// Package accountworkspace describes the workspace of an Account to the
// components that work for Accounts (see go.platform-mesh.io/subroutines/component):
// their subroutines were written for the LogicalCluster of the workspace,
// which a workspace initializer and terminator got from kcp. Here it is
// stood in for from what the workspace that holds the Account knows.
package accountworkspace

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcore "github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// Workspace is the workspace of an Account, as the workspace that holds the
// Account sees it.
type Workspace struct {
	// LogicalCluster stands in for the LogicalCluster of the Account's
	// workspace: its path and cluster annotations and its owner, the
	// Account's Workspace in the parent.
	LogicalCluster *kcpcorev1alpha1.LogicalCluster
	// Cluster is the logical cluster of the workspace; empty until kcp has
	// scheduled it.
	Cluster logicalcluster.Name
	// Ready reports whether the workspace is Ready.
	Ready bool
	// Exists is false once the Workspace is gone (or before it is created).
	Exists bool
}

// Get describes the workspace of the Account name, read with cl, the client
// of the workspace that holds the Account, whose logical cluster is parent.
func Get(ctx context.Context, cl ctrlruntimeclient.Client, parent logicalcluster.Name, name string) (Workspace, error) {
	parentLC := &kcpcorev1alpha1.LogicalCluster{}
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, parentLC); err != nil {
		return Workspace{}, fmt.Errorf("getting the LogicalCluster of the parent workspace: %w", err)
	}
	parentPath := parentLC.Annotations[kcpcore.LogicalClusterPathAnnotationKey]
	if parentPath == "" {
		return Workspace{}, fmt.Errorf("the LogicalCluster of the parent workspace has no %s annotation", kcpcore.LogicalClusterPathAnnotationKey)
	}

	out := Workspace{LogicalCluster: &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: kcpcorev1alpha1.LogicalClusterName,
			Annotations: map[string]string{
				kcpcore.LogicalClusterPathAnnotationKey: logicalcluster.NewPath(parentPath).Join(name).String(),
			},
		},
		Spec: kcpcorev1alpha1.LogicalClusterSpec{
			Owner: &kcpcorev1alpha1.LogicalClusterOwner{
				APIVersion: kcptenancyv1alpha1.SchemeGroupVersion.String(),
				Resource:   "workspaces",
				Name:       name,
				Cluster:    parent.String(),
			},
		},
	}}

	ws := &kcptenancyv1alpha1.Workspace{}
	if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, ws); err != nil {
		if apierrors.IsNotFound(err) {
			return out, nil
		}
		return Workspace{}, fmt.Errorf("getting Workspace %s: %w", name, err)
	}
	out.Exists = true
	out.LogicalCluster.Spec.Owner.UID = ws.UID
	if ws.Spec.Cluster != "" {
		out.Cluster = logicalcluster.Name(ws.Spec.Cluster)
		out.LogicalCluster.Annotations[logicalcluster.AnnotationKey] = ws.Spec.Cluster
	}
	out.Ready = ws.Status.Phase == kcpcorev1alpha1.LogicalClusterPhaseReady
	return out, nil
}
