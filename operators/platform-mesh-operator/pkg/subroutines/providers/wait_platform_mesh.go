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

package providers

import (
	"context"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"
	gcerrors "go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	WaitPlatformMeshSubroutineName  = "WaitPlatformMeshSubroutine"
	waitPlatformMeshRequeueDuration = 10 * time.Second
)

// WaitPlatformMeshSubroutine polls the PlatformMesh referenced by
// spec.platformMeshRef until its Ready condition is True.
type WaitPlatformMeshSubroutine struct {
	client ctrlruntimeclient.Client
}

func NewWaitPlatformMeshSubroutine(cl ctrlruntimeclient.Client) *WaitPlatformMeshSubroutine {
	return &WaitPlatformMeshSubroutine{client: cl}
}

func (r *WaitPlatformMeshSubroutine) GetName() string {
	return WaitPlatformMeshSubroutineName
}

func (r *WaitPlatformMeshSubroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())
	inst := obj.(*pmprovidersv1alpha1.ManagedProvider)

	if inst.Status.Phase == "" {
		inst.Status.Phase = pmprovidersv1alpha1.ManagedProviderPhasePending
	}

	pmName := inst.Spec.PlatformMeshReference.Name
	pm := &pmcorev1alpha1.PlatformMesh{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: pmName, Namespace: inst.Namespace}, pm); err != nil {
		if apierrors.IsNotFound(err) {
			log.Info().Str("platformmesh", pmName).Msg("PlatformMesh not found yet, requeuing")
			inst.Status.Phase = pmprovidersv1alpha1.ManagedProviderPhaseWaitingForPlatformMesh
			return subroutines.StopWithRequeue(waitPlatformMeshRequeueDuration, "PlatformMesh not found yet"), nil
		}
		return subroutines.OK(), gcerrors.Wrap(err, "failed to get PlatformMesh %s", pmName)
	}

	if !pm.DeletionTimestamp.IsZero() || !apimeta.IsStatusConditionTrue(pm.Status.Conditions, "Ready") {
		log.Info().Str("platformmesh", pmName).Msg("PlatformMesh not Ready yet, requeuing")
		inst.Status.Phase = pmprovidersv1alpha1.ManagedProviderPhaseWaitingForPlatformMesh
		return subroutines.StopWithRequeue(waitPlatformMeshRequeueDuration, "waiting for PlatformMesh to become Ready"), nil
	}

	log.Info().Str("platformmesh", pmName).Msg("PlatformMesh is Ready")
	return subroutines.OK(), nil
}

func (r *WaitPlatformMeshSubroutine) Finalize(_ context.Context, _ ctrlruntimeclient.Object) (subroutines.Result, error) {
	return subroutines.OK(), nil
}

func (r *WaitPlatformMeshSubroutine) Finalizers(_ ctrlruntimeclient.Object) []string {
	return []string{}
}
