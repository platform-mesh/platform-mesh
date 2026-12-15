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
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestBackupTimeout stops etcd-druid, so the snapshot tasks are never picked up. The Backup object
// and the backup command must fail after their timeout and not wait forever.
func TestBackupTimeout(t *testing.T) {
	if os.Getenv("E2E_BACKUP") != "true" {
		t.Skip("needs the backup e2e cluster; run it with task tests:e2e:backup")
	}
	e := newEnv(t)
	e.waitHealthy(20 * time.Minute)
	store := e.prepareStorage(t.TempDir())

	e.scaleDeployment("etcd-druid", 0)
	t.Cleanup(func() {
		e.scaleDeployment("etcd-druid", 1)
		e.waitHealthy(10 * time.Minute)
	})

	b := &pmbackupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-timeout", Namespace: ns},
		Spec: pmbackupv1alpha1.BackupSpec{
			StorageRef: corev1.LocalObjectReference{Name: backupStore},
			Timeout:    &metav1.Duration{Duration: 30 * time.Second},
		},
	}
	require.NoError(t, e.cl.Create(e.ctx, b))
	t.Cleanup(func() { _ = e.cl.Delete(e.ctx, b) })
	e.waitBackup(b)
	assert.Equal(t, pmbackupv1alpha1.PhaseFailed, b.Status.Phase)
	assert.Contains(t, b.Status.Message, "backup timed out after 30s")
	require.NotNil(t, b.Status.CompletionTime)
	e.logf("backup %s failed %s after the start: %s", b.Name, b.Status.CompletionTime.Sub(b.Status.StartTime.Time), b.Status.Message)

	out, err := e.cli(store, "backup", "--name", "e2e-cli-timeout", "--timeout", "30s")
	require.Error(t, err)
	assert.Contains(t, out, "backup timed out after 30s")

	assert.Empty(t, e.keys(backupBucket, store.Prefix+"/"), "a backup that timed out has no archive")
}
