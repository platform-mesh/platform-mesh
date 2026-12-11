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

package controller

import (
	"context"
	"time"

	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"
	"go.platform-mesh.io/backup-operator/pkg/storage"
	subbackup "go.platform-mesh.io/backup-operator/pkg/subroutines/backup"
	subschedule "go.platform-mesh.io/backup-operator/pkg/subroutines/schedule"
	"go.platform-mesh.io/subroutines/conditions"
	"go.platform-mesh.io/subroutines/lifecycle"

	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const backupScheduleReconcilerName = "BackupScheduleReconciler"

// BackupScheduleReconciler creates Backups on the schedule of a BackupSchedule and deletes old ones.
type BackupScheduleReconciler struct {
	lifecycle *lifecycle.Lifecycle
}

// +kubebuilder:rbac:groups=backup.platform-mesh.io,resources=backupschedules,verbs=get;list;watch
// +kubebuilder:rbac:groups=backup.platform-mesh.io,resources=backupschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=backup.platform-mesh.io,resources=backupschedules/finalizers,verbs=update
// +kubebuilder:rbac:groups=backup.platform-mesh.io,resources=backups,verbs=get;list;watch;create;delete

func NewBackupScheduleReconciler(mgr mcmanager.Manager) *BackupScheduleReconciler {
	cl := mgr.GetLocalManager().GetClient()
	lc := lifecycle.New(mgr, backupScheduleReconcilerName, func() ctrlruntimeclient.Object {
		return &pmbackupv1alpha1.BackupSchedule{}
	}, subschedule.New(cl, subbackup.FromBackupStorage(cl, storage.NewS3), time.Now)...).WithConditions(conditions.NewManager())
	return &BackupScheduleReconciler{lifecycle: lc}
}

func (r *BackupScheduleReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	return r.lifecycle.Reconcile(ctx, req)
}

// SetupWithManager also watches the Backups of a schedule, so old ones are deleted when a new one finishes.
func (r *BackupScheduleReconciler) SetupWithManager(mgr mcmanager.Manager, maxConcurrent int) error {
	return mcbuilder.ControllerManagedBy(mgr).
		Named(backupScheduleReconcilerName).
		For(&pmbackupv1alpha1.BackupSchedule{}, mcbuilder.WithEngageWithLocalCluster(true), mcbuilder.WithEngageWithProviderClusters(false)).
		Owns(&pmbackupv1alpha1.Backup{}, mcbuilder.WithEngageWithLocalCluster(true), mcbuilder.WithEngageWithProviderClusters(false)).
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: maxConcurrent}).
		Complete(r)
}
