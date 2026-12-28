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

package schedule_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	druidv1alpha1 "github.com/gardener/etcd-druid/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"
	"go.platform-mesh.io/backup-operator/internal/testfixtures"
	"go.platform-mesh.io/backup-operator/pkg/storage"
	subbackup "go.platform-mesh.io/backup-operator/pkg/subroutines/backup"
	subschedule "go.platform-mesh.io/backup-operator/pkg/subroutines/schedule"
	"go.platform-mesh.io/subroutines"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func newSchedule(schedule string, created time.Time) *pmbackupv1alpha1.BackupSchedule {
	return &pmbackupv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name: "nightly", Namespace: testfixtures.Namespace, UID: "schedule-uid",
			CreationTimestamp: metav1.NewTime(created),
		},
		Spec: pmbackupv1alpha1.BackupScheduleSpec{
			Schedule:                      schedule,
			StorageRef:                    corev1.LocalObjectReference{Name: testfixtures.Storage},
			SuccessfulBackupsHistoryLimit: ptr.To[int32](7),
			FailedBackupsHistoryLimit:     ptr.To[int32](3),
		},
	}
}

// ownedBackup is a Backup of the schedule nightly, created at created.
func ownedBackup(name string, created time.Time, phase pmbackupv1alpha1.Phase, archive string) *pmbackupv1alpha1.Backup {
	b := &pmbackupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: testfixtures.Namespace,
			CreationTimestamp: metav1.NewTime(created),
			Labels:            map[string]string{pmbackupv1alpha1.ScheduleLabel: "nightly"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: pmbackupv1alpha1.SchemeGroupVersion.String(), Kind: "BackupSchedule",
				Name: "nightly", UID: "schedule-uid", Controller: ptr.To(true),
			}},
		},
		Spec:   pmbackupv1alpha1.BackupSpec{StorageRef: corev1.LocalObjectReference{Name: testfixtures.Storage}},
		Status: pmbackupv1alpha1.BackupStatus{Phase: phase, Archive: archive},
	}
	if phase.IsFinished() {
		b.Status.CompletionTime = ptr.To(metav1.NewTime(created.Add(time.Minute)))
	}
	return b
}

func run(t *testing.T, cl ctrlruntimeclient.Client, stores *storage.MemoryFactory, now time.Time, bs *pmbackupv1alpha1.BackupSchedule) subroutines.Result {
	t.Helper()
	subs := subschedule.New(cl, subbackup.FromBackupStorage(cl, stores.NewStore), func() time.Time { return now })
	res, _ := testfixtures.Run(context.Background(), t, subs, bs)
	return res
}

func scheduleRequeue(t *testing.T, cl ctrlruntimeclient.Client, now time.Time, bs *pmbackupv1alpha1.BackupSchedule) subroutines.Result {
	t.Helper()
	s := subschedule.New(cl, nil, func() time.Time { return now })[0]
	res, err := s.(subroutines.Processor).Process(context.Background(), bs)
	require.NoError(t, err)
	return res
}

func backupNames(t *testing.T, cl ctrlruntimeclient.Client) []string {
	t.Helper()
	list := &pmbackupv1alpha1.BackupList{}
	require.NoError(t, cl.List(context.Background(), list, ctrlruntimeclient.InNamespace(testfixtures.Namespace)))
	names := make([]string, 0, len(list.Items))
	for _, b := range list.Items {
		names = append(names, b.Name)
	}
	return names
}

func TestScheduleCreatesBackupWhenDue(t *testing.T) {
	cl := testfixtures.Cluster(t)
	bs := newSchedule("0 2 * * *", at("2026-12-09T12:00:00Z"))

	res := scheduleRequeue(t, cl, at("2026-12-10T02:00:30Z"), bs)
	assert.True(t, res.IsContinue())
	assert.Equal(t, 24*time.Hour-30*time.Second+time.Second, res.Requeue(), "requeue at the next run")

	b := &pmbackupv1alpha1.Backup{}
	require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "nightly-20261210-0200"}, b))
	assert.Equal(t, testfixtures.Storage, b.Spec.StorageRef.Name)
	assert.Equal(t, "nightly", b.Labels[pmbackupv1alpha1.ScheduleLabel])
	assert.True(t, metav1.IsControlledBy(b, bs), "the schedule owns the backup")
	assert.Equal(t, at("2026-12-10T02:00:00Z"), bs.Status.LastScheduleTime.UTC())
	assert.Equal(t, "nightly-20261210-0200", bs.Status.LastBackup)
}

func TestScheduleWaitsForNextRun(t *testing.T) {
	cl := testfixtures.Cluster(t)
	bs := newSchedule("0 2 * * *", at("2026-12-09T12:00:00Z"))

	res := scheduleRequeue(t, cl, at("2026-12-10T01:00:00Z"), bs)
	assert.Equal(t, time.Hour+time.Second, res.Requeue())
	assert.Empty(t, backupNames(t, cl))
	assert.Nil(t, bs.Status.LastScheduleTime)
}

func TestScheduleTakesOnlyTheLastMissedRun(t *testing.T) {
	cl := testfixtures.Cluster(t)
	bs := newSchedule("0 2 * * *", at("2026-12-01T00:00:00Z"))

	scheduleRequeue(t, cl, at("2026-12-10T03:00:00Z"), bs)
	assert.Equal(t, []string{"nightly-20261210-0200"}, backupNames(t, cl))

	// the same run again, for example when the status update failed, does not create a second backup
	bs.Status = pmbackupv1alpha1.BackupScheduleStatus{}
	scheduleRequeue(t, cl, at("2026-12-10T03:00:00Z"), bs)
	assert.Equal(t, []string{"nightly-20261210-0200"}, backupNames(t, cl))
}

func TestScheduleSkipsRunWhileBackupRuns(t *testing.T) {
	running := ownedBackup("nightly-20261209-0200", at("2026-12-09T02:00:00Z"), pmbackupv1alpha1.PhaseRunning, "")
	cl := testfixtures.Cluster(t, running)
	bs := newSchedule("0 2 * * *", at("2026-12-08T12:00:00Z"))
	bs.Status.LastScheduleTime = ptr.To(metav1.NewTime(at("2026-12-09T02:00:00Z")))

	res := scheduleRequeue(t, cl, at("2026-12-10T02:00:10Z"), bs)
	assert.True(t, res.IsContinue())
	assert.Equal(t, []string{"nightly-20261209-0200"}, backupNames(t, cl))
	assert.Equal(t, at("2026-12-10T02:00:00Z"), bs.Status.LastScheduleTime.UTC(), "the skipped run is not taken later")
	assert.Contains(t, bs.Status.Message, "backup nightly-20261209-0200 still runs")
}

func TestScheduleSuspended(t *testing.T) {
	cl := testfixtures.Cluster(t)
	bs := newSchedule("0 2 * * *", at("2026-12-09T12:00:00Z"))
	bs.Spec.Suspend = true

	res := scheduleRequeue(t, cl, at("2026-12-10T02:00:30Z"), bs)
	assert.True(t, res.IsSkip())
	assert.Empty(t, backupNames(t, cl))
	assert.Equal(t, "suspended", bs.Status.Message)
}

func TestScheduleInvalid(t *testing.T) {
	cl := testfixtures.Cluster(t)
	bs := newSchedule("every night", at("2026-12-09T12:00:00Z"))

	res := scheduleRequeue(t, cl, at("2026-12-10T02:00:30Z"), bs)
	assert.True(t, res.IsStop(), "a retry does not fix the schedule")
	assert.Contains(t, bs.Status.Message, `invalid schedule "every night"`)
	assert.Empty(t, backupNames(t, cl))
}

func TestCleanupDeletesOldBackupsAndArchives(t *testing.T) {
	day := func(d int) time.Time { return at("2026-12-01T02:00:00Z").AddDate(0, 0, d) }
	archive := func(name string) string { return "backups/" + testfixtures.Namespace + "/" + name + ".tar" }
	manual := &pmbackupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "manual", Namespace: testfixtures.Namespace, CreationTimestamp: metav1.NewTime(day(0))},
		Status:     pmbackupv1alpha1.BackupStatus{Phase: pmbackupv1alpha1.PhaseCompleted, Archive: archive("manual")},
	}
	cl := testfixtures.Cluster(t,
		manual,
		ownedBackup("c1", day(1), pmbackupv1alpha1.PhaseCompleted, archive("c1")),
		ownedBackup("c2", day(2), pmbackupv1alpha1.PhaseCompleted, archive("c2")),
		ownedBackup("f3", day(3), pmbackupv1alpha1.PhaseFailed, archive("f3")),
		ownedBackup("c4", day(4), pmbackupv1alpha1.PhaseCompleted, archive("c4")),
		ownedBackup("f5", day(5), pmbackupv1alpha1.PhaseFailed, ""),
		ownedBackup("r6", day(6), pmbackupv1alpha1.PhaseRunning, ""),
	)
	stores := &storage.MemoryFactory{}
	bucket := stores.Bucket(testfixtures.BackupBkt)
	for _, name := range []string{"manual", "c1", "c2", "f3", "c4"} {
		require.NoError(t, storage.PutBytes(context.Background(), bucket, archive(name), []byte(name)))
	}
	bs := newSchedule("0 2 * * *", day(0))
	bs.Spec.SuccessfulBackupsHistoryLimit = ptr.To[int32](2)
	bs.Spec.FailedBackupsHistoryLimit = ptr.To[int32](1)
	bs.Status.LastScheduleTime = ptr.To(metav1.NewTime(day(6)))

	res := run(t, cl, stores, day(6).Add(time.Hour), bs)
	assert.True(t, res.IsContinue())

	assert.ElementsMatch(t, []string{"manual", "c2", "c4", "f5", "r6"}, backupNames(t, cl),
		"the 2 newest completed, the newest failed, the running one and the one of another owner stay")
	assert.Equal(t, []string{archive("c2"), archive("c4"), archive("manual")}, bucket.Keys())
	assert.Equal(t, day(4).Add(time.Minute), bs.Status.LastSuccessfulTime.UTC())
}

func TestCleanupKeepsBackupWhenArchiveCanNotBeDeleted(t *testing.T) {
	cl := testfixtures.Cluster(t,
		ownedBackup("c1", at("2026-12-01T02:00:00Z"), pmbackupv1alpha1.PhaseCompleted, "backups/c1.tar"),
		ownedBackup("c2", at("2026-12-02T02:00:00Z"), pmbackupv1alpha1.PhaseCompleted, "backups/c2.tar"),
	)
	require.NoError(t, cl.Delete(context.Background(), &pmbackupv1alpha1.BackupStorage{
		ObjectMeta: metav1.ObjectMeta{Name: testfixtures.Storage, Namespace: testfixtures.Namespace},
	}))
	bs := newSchedule("0 2 * * *", at("2026-12-01T00:00:00Z"))
	bs.Spec.SuccessfulBackupsHistoryLimit = ptr.To[int32](1)
	bs.Status.LastScheduleTime = ptr.To(metav1.NewTime(at("2026-12-02T02:00:00Z")))

	cleanup := subschedule.New(cl, subbackup.FromBackupStorage(cl, (&storage.MemoryFactory{}).NewStore), time.Now)[1]
	_, err := cleanup.(subroutines.Processor).Process(context.Background(), bs)
	require.ErrorContains(t, err, "deleting old backup c1: backupstorage s3 not found")

	err = cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "c1"}, &pmbackupv1alpha1.Backup{})
	assert.False(t, apierrors.IsNotFound(err), "the backup stays, so the archive is deleted on the next try")
}

// startScheduled creates a Backup of the schedule nightly and runs it until preflight passed and its
// snapshot tasks exist. The returned func runs it again and stores the status like the controller
// does, with a merge patch.
func startScheduled(t *testing.T, cl ctrlruntimeclient.Client, subs []subroutines.Subroutine) (*pmbackupv1alpha1.Backup, func()) {
	t.Helper()
	ctx := context.Background()
	b := ownedBackup("nightly-20260101-0000", at("2026-01-01T00:00:00Z"), "", "")
	require.NoError(t, cl.Create(ctx, b))
	testfixtures.Run(ctx, t, subs, b)
	require.NotEmpty(t, b.Status.Archive)
	require.NoError(t, cl.Status().Update(ctx, b))
	stored := b.DeepCopy()
	return b, func() {
		testfixtures.Run(ctx, t, subs, b)
		require.NoError(t, cl.Status().Patch(ctx, b, ctrlruntimeclient.MergeFrom(stored)))
	}
}

// A Backup that fails after preflight does not keep its key, so the cleanup does not delete the
// archive that another run with the same name wrote there.
func TestCleanupKeepsArchiveOfOtherRun(t *testing.T) {
	for name, breakRun := range map[string]func(*testing.T, ctrlruntimeclient.Client, *pmbackupv1alpha1.Backup){
		// nothing more to break, the upload finds the archive of the other run
		"upload conflict": func(*testing.T, ctrlruntimeclient.Client, *pmbackupv1alpha1.Backup) {},
		"snapshot task failed": func(t *testing.T, cl ctrlruntimeclient.Client, b *pmbackupv1alpha1.Backup) {
			task := &druidv1alpha1.EtcdOpsTask{}
			require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: b.Namespace, Name: b.Status.Etcds[0].Task}, task))
			task.Status.State = ptr.To(druidv1alpha1.TaskStateFailed)
			require.NoError(t, cl.Status().Update(context.Background(), task))
		},
		"timeout": func(_ *testing.T, _ ctrlruntimeclient.Client, b *pmbackupv1alpha1.Backup) {
			b.Status.StartTime = &metav1.Time{Time: time.Now().Add(-2 * time.Hour)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cl := testfixtures.Cluster(t)
			stores := &storage.MemoryFactory{}
			subs := subbackup.New(cl, stores, subbackup.FromBackupStorage(cl, stores.NewStore), time.Hour)
			b, rerun := startScheduled(t, cl, subs)
			key := b.Status.Archive

			// another installation with the same bucket has a run of the same name, it completes first
			other := &pmbackupv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: b.Name, Namespace: b.Namespace}, Spec: b.Spec}
			testfixtures.Run(ctx, t, subs, other)
			testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
			testfixtures.Run(ctx, t, subs, other)
			require.Equal(t, pmbackupv1alpha1.PhaseCompleted, other.Status.Phase, other.Status.Message)
			bucket := stores.Bucket(testfixtures.BackupBkt)
			want, err := storage.GetBytes(ctx, bucket, key)
			require.NoError(t, err)

			breakRun(t, cl, b)
			rerun()
			failed := &pmbackupv1alpha1.Backup{}
			require.NoError(t, cl.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(b), failed))
			require.Equal(t, pmbackupv1alpha1.PhaseFailed, failed.Status.Phase, failed.Status.Message)
			assert.Empty(t, failed.Status.Archive)

			bs := newSchedule("0 0 1 1 *", at("2026-01-01T00:00:00Z"))
			bs.Spec.FailedBackupsHistoryLimit = ptr.To[int32](0)
			run(t, cl, stores, at("2026-01-01T01:00:00Z"), bs)

			assert.Empty(t, backupNames(t, cl), "the failed backup is deleted")
			got, err := storage.GetBytes(ctx, bucket, key)
			require.NoError(t, err, "the archive of the other run is kept")
			assert.True(t, bytes.Equal(want, got), "the archive of the other run is unchanged")
		})
	}
}

// A completed Backup keeps its key, the cleanup deletes its archive.
func TestCleanupDeletesArchiveOfCompletedRun(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	subs := subbackup.New(cl, stores, subbackup.FromBackupStorage(cl, stores.NewStore), time.Hour)
	b, rerun := startScheduled(t, cl, subs)
	testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
	rerun()
	require.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase, b.Status.Message)
	require.Equal(t, []string{b.Status.Archive}, stores.Bucket(testfixtures.BackupBkt).Keys())

	bs := newSchedule("0 0 1 1 *", at("2026-01-01T00:00:00Z"))
	bs.Spec.SuccessfulBackupsHistoryLimit = ptr.To[int32](0)
	run(t, cl, stores, at("2026-01-01T01:00:00Z"), bs)

	assert.Empty(t, backupNames(t, cl))
	assert.Empty(t, stores.Bucket(testfixtures.BackupBkt).Keys())
}
