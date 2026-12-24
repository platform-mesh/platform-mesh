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

package backup

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// TestBackupSchedule creates a BackupSchedule that runs every minute. A Backup must complete within
// about 2 minutes, and after the next run only the newest Backup and its archive are left.
func TestBackupSchedule(t *testing.T) {
	if os.Getenv("E2E_BACKUP") != "true" {
		t.Skip("needs the backup e2e cluster; run it with task tests:e2e:backup")
	}
	e := newEnv(t)
	e.waitHealthy(20 * time.Minute)
	store := e.prepareStorage(t.TempDir())

	bs := &pmbackupv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-schedule", Namespace: ns},
		Spec: pmbackupv1alpha1.BackupScheduleSpec{
			Schedule:                      "* * * * *",
			StorageRef:                    corev1.LocalObjectReference{Name: backupStore},
			SuccessfulBackupsHistoryLimit: ptr.To[int32](1),
			FailedBackupsHistoryLimit:     ptr.To[int32](1),
		},
	}
	_ = e.cl.Delete(e.ctx, bs)
	require.NoError(t, e.cl.Create(e.ctx, bs))
	t.Cleanup(func() { _ = e.cl.Delete(e.ctx, bs) })
	created := time.Now()

	first := e.waitScheduledBackup(bs, "", 2*time.Minute)
	e.logf("backup %s completed %s after the schedule was created", first.Name, time.Since(created).Round(time.Second))

	second := e.waitScheduledBackup(bs, first.Name, 2*time.Minute)
	e.logf("backup %s completed", second.Name)

	archives := func() []string {
		var out []string
		for _, k := range e.keys(backupBucket, store.Prefix+"/"+ns+"/") {
			if strings.Contains(k, "/"+bs.Name+"-") {
				out = append(out, k)
			}
		}
		return out
	}
	e.eventually(time.Minute, "only the newest backup and archive are left", func() (string, error) {
		names, err := e.scheduledBackups(bs)
		if err != nil {
			return "", err
		}
		// a third run can start while we wait, a running backup is not cleaned up
		var done []string
		for _, b := range names {
			if b.Status.Phase.IsFinished() {
				done = append(done, b.Name)
			}
		}
		if len(done) != 1 || len(archives()) > 2 {
			return fmt.Sprintf("finished backups %v, archives %v", done, archives()), nil
		}
		return "", nil
	})
	assert.NotContains(t, archives(), store.Prefix+"/"+ns+"/"+first.Name+".tar", "the archive of the old backup is deleted")

	require.NoError(t, e.cl.Get(e.ctx, ctrlruntimeclient.ObjectKeyFromObject(bs), bs))
	require.NotNil(t, bs.Status.LastSuccessfulTime)
	assert.False(t, bs.Status.LastSuccessfulTime.Before(second.Status.CompletionTime), "last successful time is set")
}

// scheduledBackups lists the Backups that the schedule created.
func (e *env) scheduledBackups(bs *pmbackupv1alpha1.BackupSchedule) ([]pmbackupv1alpha1.Backup, error) {
	list := &pmbackupv1alpha1.BackupList{}
	err := e.cl.List(e.ctx, list, ctrlruntimeclient.InNamespace(ns), ctrlruntimeclient.MatchingLabels{pmbackupv1alpha1.ScheduleLabel: bs.Name})
	return list.Items, err
}

// waitScheduledBackup waits for a completed Backup of the schedule other than after.
func (e *env) waitScheduledBackup(bs *pmbackupv1alpha1.BackupSchedule, after string, timeout time.Duration) pmbackupv1alpha1.Backup {
	var got pmbackupv1alpha1.Backup
	e.eventually(timeout, "a new scheduled backup completed", func() (string, error) {
		backups, err := e.scheduledBackups(bs)
		if err != nil {
			return "", err
		}
		var state []string
		for _, b := range backups {
			if b.Name <= after {
				continue
			}
			if b.Status.Phase == pmbackupv1alpha1.PhaseFailed {
				e.t.Fatalf("backup %s failed: %s", b.Name, b.Status.Message)
			}
			if b.Status.Phase == pmbackupv1alpha1.PhaseCompleted {
				got = b
				return "", nil
			}
			state = append(state, b.Name+" "+string(b.Status.Phase))
		}
		return fmt.Sprintf("backups %v", state), nil
	})
	return got
}
