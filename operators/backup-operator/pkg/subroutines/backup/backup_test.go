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

package backup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	druidv1alpha1 "github.com/gardener/etcd-druid/api/core/v1alpha1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	archivev1alpha1 "go.platform-mesh.io/apis/backup/archive/v1alpha1"
	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"
	"go.platform-mesh.io/backup-operator/internal/testfixtures"
	"go.platform-mesh.io/backup-operator/pkg/archive"
	"go.platform-mesh.io/backup-operator/pkg/manifest"
	"go.platform-mesh.io/backup-operator/pkg/storage"
	subbackup "go.platform-mesh.io/backup-operator/pkg/subroutines/backup"
	"go.platform-mesh.io/subroutines"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func newBackup(name string) *pmbackupv1alpha1.Backup {
	return &pmbackupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testfixtures.Namespace},
		Spec:       pmbackupv1alpha1.BackupSpec{StorageRef: corev1.LocalObjectReference{Name: testfixtures.Storage}},
	}
}

func newSubs(cl ctrlruntimeclient.Client, stores *storage.MemoryFactory) []subroutines.Subroutine {
	return subbackup.New(cl, stores, subbackup.FromBackupStorage(cl, stores.NewStore), 0)
}

// extract reads the archive of a completed backup.
func extract(t *testing.T, stores *storage.MemoryFactory, key string) *archive.Extracted {
	t.Helper()
	data, err := storage.GetBytes(context.Background(), stores.Bucket(testfixtures.BackupBkt), key)
	require.NoError(t, err)
	x, err := archive.Extract(bytes.NewReader(data), testfixtures.Key, t.TempDir())
	require.NoError(t, err)
	return x
}

func TestBackupCompletes(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	subs := newSubs(cl, stores)
	b := newBackup("daily")
	b.UID = "uid-daily"

	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue())
	assert.Equal(t, "EtcdSnapshot", stoppedAt)
	assert.Equal(t, pmbackupv1alpha1.PhaseRunning, b.Status.Phase)
	assert.Equal(t, "backups/platform-mesh-system/daily.tar", b.Status.Archive)

	tasks := &druidv1alpha1.EtcdOpsTaskList{}
	require.NoError(t, cl.List(ctx, tasks))
	require.Len(t, tasks.Items, 3, "one task for each etcd, all created in the first run")
	assert.Equal(t, druidv1alpha1.OnDemandSnapshotTypeFull, tasks.Items[0].Spec.Config.OnDemandSnapshot.Type)
	assert.Equal(t, "daily", tasks.Items[0].OwnerReferences[0].Name)

	// a second run while druid is busy does not create more tasks
	res, _ = testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue())
	require.NoError(t, cl.List(ctx, tasks))
	require.Len(t, tasks.Items, 3)

	testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
	res, stoppedAt = testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsContinue(), "stopped at %s", stoppedAt)
	assert.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase)
	assert.NotNil(t, b.Status.CompletionTime)
	assert.Equal(t, 3, b.Status.Secrets)
	assert.Equal(t, []string{"backups/platform-mesh-system/daily.tar"}, stores.Bucket(testfixtures.BackupBkt).Keys(), "one archive, nothing else")

	x := extract(t, stores, b.Status.Archive)
	m := x.Manifest
	require.Len(t, m.Etcds, 3)
	for _, e := range m.Etcds {
		data, err := x.ReadAll(e.Entry())
		require.NoError(t, err)
		assert.Equal(t, "snapshot "+e.Name+"100", string(data))
		assert.Equal(t, manifest.SHA256(data), e.SHA256)
		assert.Equal(t, testfixtures.StorePrefix(e.Name), e.StorePrefix)
		assert.Equal(t, "Full-00000000-00000100-1", e.Snapshot)
	}
	assert.Equal(t, []string{"root"}, m.Topology.RootShards)
	assert.Equal(t, []string{"triton"}, m.Topology.Shards)

	plain, err := x.ReadAll(manifest.PKIEntry)
	require.NoError(t, err)
	bundle := &archivev1alpha1.Bundle{}
	require.NoError(t, json.Unmarshal(plain, bundle))
	names := make([]string, 0, len(bundle.Secrets))
	for _, s := range bundle.Secrets {
		names = append(names, s.Name)
	}
	assert.Equal(t, testfixtures.KcpPKISecrets, names)

	// a finished backup is not run again
	res, _ = testfixtures.Run(ctx, t, subs, b)
	assert.True(t, res.IsSkipAll())
	assert.True(t, res.Ready())
}

// A Backup with phase Pending starts like a new one: it gets a start time, keeps it while it runs,
// and the archive is created at that time.
func TestBackupStarts(t *testing.T) {
	for name, phase := range map[string]pmbackupv1alpha1.Phase{
		"no phase": "",
		"pending":  pmbackupv1alpha1.PhasePending,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cl := testfixtures.Cluster(t)
			stores := &storage.MemoryFactory{}
			subs := subbackup.New(cl, stores, subbackup.FromBackupStorage(cl, stores.NewStore), time.Hour)
			b := newBackup("daily")
			b.Status.Phase = phase

			res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
			require.True(t, res.IsStopWithRequeue(), "stopped at %s: %s", stoppedAt, b.Status.Message)
			assert.Equal(t, "EtcdSnapshot", stoppedAt)
			assert.Equal(t, pmbackupv1alpha1.PhaseRunning, b.Status.Phase)
			require.NotNil(t, b.Status.StartTime)
			assert.False(t, b.Status.StartTime.IsZero())
			start := *b.Status.StartTime

			// the running backup keeps its start time, the timeout does not start again
			res, _ = testfixtures.Run(ctx, t, subs, b)
			require.True(t, res.IsStopWithRequeue(), b.Status.Message)
			assert.Equal(t, start, *b.Status.StartTime)

			testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
			res, stoppedAt = testfixtures.Run(ctx, t, subs, b)
			require.True(t, res.IsContinue(), "stopped at %s: %s", stoppedAt, b.Status.Message)
			assert.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase)
			assert.Equal(t, start, *b.Status.StartTime)
			assert.Equal(t, start.Unix(), extract(t, stores, b.Status.Archive).Manifest.CreatedAt.Unix())
		})
	}
}

func TestBackupPreflightFails(t *testing.T) {
	tests := map[string]struct {
		change func(t *testing.T, cl ctrlruntimeclient.Client)
		msg    string
	}{
		"etcd not ready": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				e := &druidv1alpha1.Etcd{}
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "etcd-kcp-triton"}, e))
				e.Status.Ready = ptr.To(false)
				require.NoError(t, cl.Status().Update(context.Background(), e))
			},
			msg: "etcd etcd-kcp-triton is not ready",
		},
		"shard etcd without store": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				e := &druidv1alpha1.Etcd{}
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "etcd-kcp"}, e))
				e.Spec.Backup.Store = nil
				require.NoError(t, cl.Update(context.Background(), e))
			},
			msg: "etcd etcd-kcp has no backup store, it is the etcd of RootShard root",
		},
		"shard etcd is not a druid etcd": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				shard := &unstructured.Unstructured{}
				shard.SetGroupVersionKind(schema.GroupVersionKind{Group: "operator.kcp.io", Version: "v1alpha1", Kind: "Shard"})
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "triton"}, shard))
				require.NoError(t, unstructured.SetNestedStringSlice(shard.Object, []string{"https://etcd.example.com:2379"}, "spec", "etcd", "endpoints"))
				require.NoError(t, cl.Update(context.Background(), shard))
			},
			msg: "Shard triton uses etcd https://etcd.example.com:2379, it is not an etcd-druid Etcd in namespace platform-mesh-system",
		},
		"shard not running": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				shard := &unstructured.Unstructured{}
				shard.SetGroupVersionKind(schema.GroupVersionKind{Group: "operator.kcp.io", Version: "v1alpha1", Kind: "Shard"})
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "triton"}, shard))
				require.NoError(t, unstructured.SetNestedField(shard.Object, "Provisioning", "status", "phase"))
				require.NoError(t, cl.Update(context.Background(), shard))
			},
			msg: `Shard triton is not running (phase "Provisioning")`,
		},
		"shard without phase": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				shard := &unstructured.Unstructured{}
				shard.SetGroupVersionKind(schema.GroupVersionKind{Group: "operator.kcp.io", Version: "v1alpha1", Kind: "Shard"})
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "triton"}, shard))
				unstructured.RemoveNestedField(shard.Object, "status", "phase")
				require.NoError(t, cl.Update(context.Background(), shard))
			},
			msg: `Shard triton is not running (phase "")`,
		},
		"store prefixes overlap": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				e := &druidv1alpha1.Etcd{}
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "etcd-kcp"}, e))
				e.Spec.Backup.Store.Prefix = "etcd-kcp"
				require.NoError(t, cl.Update(context.Background(), e))
			},
			msg: `etcd etcd-kcp-triton: store prefix "etcd-kcp-triton-store" starts with "etcd-kcp" of etcd etcd-kcp in the same bucket, druid would mix their snapshots`,
		},
		"short encryption key": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				s := &corev1.Secret{}
				require.NoError(t, cl.Get(context.Background(), types.NamespacedName{Namespace: testfixtures.Namespace, Name: "backup-key"}, s))
				s.Data["key"] = []byte("short")
				require.NoError(t, cl.Update(context.Background(), s))
			},
			msg: "encryption key secret backup-key: key must be 32 bytes, got 5",
		},
		"backupstorage missing": {
			change: func(t *testing.T, cl ctrlruntimeclient.Client) {
				bs := &pmbackupv1alpha1.BackupStorage{ObjectMeta: metav1.ObjectMeta{Namespace: testfixtures.Namespace, Name: testfixtures.Storage}}
				require.NoError(t, cl.Delete(context.Background(), bs))
			},
			msg: "backupstorage s3 not found",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cl := testfixtures.Cluster(t)
			tc.change(t, cl)
			b := newBackup("daily")
			res, stoppedAt := testfixtures.Run(ctx, t, newSubs(cl, &storage.MemoryFactory{}), b)
			assert.True(t, res.IsStop())
			assert.Equal(t, "Preflight", stoppedAt)
			assert.Equal(t, pmbackupv1alpha1.PhaseFailed, b.Status.Phase)
			assert.Equal(t, tc.msg, b.Status.Message)

			tasks := &druidv1alpha1.EtcdOpsTaskList{}
			require.NoError(t, cl.List(ctx, tasks))
			assert.Empty(t, tasks.Items, "nothing is started when preflight fails")

			res, _ = testfixtures.Run(ctx, t, newSubs(cl, &storage.MemoryFactory{}), b)
			assert.True(t, res.IsSkipAll())
			assert.False(t, res.Ready())
		})
	}
}

// The cache server etcd may have no store, its data can be rebuilt from the shards.
func TestBackupSkipsEtcdWithoutStore(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	e := &druidv1alpha1.Etcd{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Namespace: testfixtures.Namespace, Name: "etcd-cache"}, e))
	e.Spec.Backup.Store = nil
	require.NoError(t, cl.Update(ctx, e))
	stores := &storage.MemoryFactory{}
	subs := newSubs(cl, stores)
	b := newBackup("daily")

	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue())
	assert.Equal(t, "EtcdSnapshot", stoppedAt)
	require.Len(t, b.Status.Etcds, 2)
	assert.Equal(t, "etcd-kcp", b.Status.Etcds[0].Name)
	assert.Equal(t, "etcd-kcp-triton", b.Status.Etcds[1].Name)
	for _, s := range b.Status.Etcds {
		assert.True(t, strings.HasPrefix(s.Task, "daily-"+s.Name), s.Task)
	}
	assert.Equal(t, "preflight passed, etcds without backup store skipped: etcd-cache", b.Status.Message)

	testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
	res, stoppedAt = testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsContinue(), "stopped at %s", stoppedAt)
	assert.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase)
	x := extract(t, stores, b.Status.Archive)
	names := make([]string, 0, len(x.Manifest.Etcds))
	for _, me := range x.Manifest.Etcds {
		names = append(names, me.Name)
	}
	assert.Equal(t, []string{"etcd-kcp", "etcd-kcp-triton"}, names)
}

// An error of the API server while the BackupStorage is read is retried, it does not fail the Backup.
func TestBackupPreflightRetriesAPIErrors(t *testing.T) {
	ctx := context.Background()
	broken := true
	cl := interceptor.NewClient(testfixtures.Cluster(t).(ctrlruntimeclient.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, c ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
			if _, ok := obj.(*corev1.Secret); ok && broken {
				return apierrors.NewServiceUnavailable("etcd is restarting")
			}
			return c.Get(ctx, key, obj, opts...)
		},
	})
	subs := newSubs(cl, &storage.MemoryFactory{})
	b := newBackup("daily")
	_, err := subs[0].(subroutines.Processor).Process(ctx, b)
	require.NoError(t, err)

	_, err = subs[1].(subroutines.Processor).Process(ctx, b)
	require.Error(t, err)
	assert.Equal(t, pmbackupv1alpha1.PhaseRunning, b.Status.Phase)

	broken = false
	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue(), b.Status.Message)
	assert.Equal(t, "EtcdSnapshot", stoppedAt)
}

func TestBackupFailsWhenSnapshotTaskFails(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	subs := newSubs(cl, stores)
	b := newBackup("daily")
	testfixtures.Run(ctx, t, subs, b)

	task := &druidv1alpha1.EtcdOpsTask{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Namespace: testfixtures.Namespace, Name: b.Status.Etcds[1].Task}, task))
	task.Status.State = ptr.To(druidv1alpha1.TaskStateFailed)
	require.NoError(t, cl.Status().Update(ctx, task))

	res, _ := testfixtures.Run(ctx, t, subs, b)
	assert.True(t, res.IsStop())
	assert.Equal(t, pmbackupv1alpha1.PhaseFailed, b.Status.Phase)
	assert.Contains(t, b.Status.Message, "snapshot of etcd etcd-kcp")
	assert.Empty(t, stores.Bucket(testfixtures.BackupBkt).Keys(), "a failed backup has no archive")
}

func TestBackupTimesOut(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	subs := subbackup.New(cl, stores, subbackup.FromBackupStorage(cl, stores.NewStore), time.Hour)
	b := newBackup("daily")
	// druid never picks up the snapshot tasks
	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue(), "stopped at %s: %s", stoppedAt, b.Status.Message)

	b.Status.StartTime = &metav1.Time{Time: time.Now().Add(-61 * time.Minute)}
	res, stoppedAt = testfixtures.Run(ctx, t, subs, b)
	assert.True(t, res.IsStop())
	assert.Equal(t, "Start", stoppedAt)
	assert.Equal(t, pmbackupv1alpha1.PhaseFailed, b.Status.Phase)
	assert.Contains(t, b.Status.Message, "backup timed out after 1h0m0s")
	assert.NotNil(t, b.Status.CompletionTime)
	assert.Empty(t, stores.Bucket(testfixtures.BackupBkt).Keys(), "a failed backup has no archive")
}

// hangingStore never finishes an upload, like a stuck connection to S3.
type hangingStore struct{ storage.Store }

func (hangingStore) Put(ctx context.Context, _ string, _ io.Reader, _ int64) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestBackupTimeoutCancelsUpload(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	target := &subbackup.Target{Store: hangingStore{stores.Bucket("cli")}, Prefix: "manual", Key: testfixtures.Key}
	subs := subbackup.New(cl, stores, &subbackup.Destination{Fixed: target}, time.Hour)
	b := &pmbackupv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: "cli", Namespace: testfixtures.Namespace}}
	testfixtures.Run(ctx, t, subs, b)
	testfixtures.SimulateDruid(ctx, t, cl, stores, 100)

	b.Status.StartTime = &metav1.Time{Time: time.Now().Add(-time.Hour + 500*time.Millisecond)}
	start := time.Now()
	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	assert.True(t, res.IsStop())
	assert.Equal(t, "Archive", stoppedAt)
	assert.Equal(t, pmbackupv1alpha1.PhaseFailed, b.Status.Phase)
	assert.Contains(t, b.Status.Message, "backup timed out after 1h0m0s")
	assert.Less(t, time.Since(start), 10*time.Second, "the upload is cancelled at the deadline")
}

func TestBackupSpecTimeout(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator time.Duration
		spec     time.Duration
		running  time.Duration
		failed   bool
	}{
		{name: "spec is shorter than the operator timeout", operator: time.Hour, spec: time.Minute, running: 2 * time.Minute, failed: true},
		{name: "spec is longer than the operator timeout", operator: time.Minute, spec: time.Hour, running: 2 * time.Minute},
		{name: "0s in spec means no timeout", operator: time.Minute, running: 24 * time.Hour},
		{name: "operator timeout 0 means no timeout", running: 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cl := testfixtures.Cluster(t)
			stores := &storage.MemoryFactory{}
			b := newBackup("daily")
			if tc.spec > 0 || tc.operator > 0 {
				b.Spec.Timeout = &metav1.Duration{Duration: tc.spec}
			}
			b.Status.Phase = pmbackupv1alpha1.PhaseRunning
			b.Status.StartTime = &metav1.Time{Time: time.Now().Add(-tc.running)}
			subs := subbackup.New(cl, stores, subbackup.FromBackupStorage(cl, stores.NewStore), tc.operator)

			_, err := subs[0].(subroutines.Processor).Process(ctx, b)
			require.NoError(t, err)
			if tc.failed {
				assert.Equal(t, pmbackupv1alpha1.PhaseFailed, b.Status.Phase)
				assert.Contains(t, b.Status.Message, "backup timed out after "+tc.spec.String())
			} else {
				assert.Equal(t, pmbackupv1alpha1.PhaseRunning, b.Status.Phase, b.Status.Message)
			}
		})
	}
}

func TestBackupSkipsSnapshotFromBeforeTask(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	subs := newSubs(cl, stores)
	// the clock of druid is far ahead, the time in the name must not matter
	old := testfixtures.StorePrefix("etcd-kcp") + "/v2/Full-00000000-00000050-4000000000"
	require.NoError(t, storage.PutBytes(ctx, stores.Bucket(testfixtures.EtcdBucket), old, []byte("old")))
	b := newBackup("daily")
	testfixtures.Run(ctx, t, subs, b)

	task := &druidv1alpha1.EtcdOpsTask{}
	require.NoError(t, cl.Get(ctx, types.NamespacedName{Namespace: testfixtures.Namespace, Name: b.Status.Etcds[1].Task}, task))
	task.Status.State = ptr.To(druidv1alpha1.TaskStateSucceeded)
	require.NoError(t, cl.Status().Update(ctx, task))
	_, err := subs[2].(subroutines.Processor).Process(ctx, b)
	assert.ErrorContains(t, err, "no full snapshot of etcd etcd-kcp found after task", "only the snapshot from before the task is there")

	snap := testfixtures.StorePrefix("etcd-kcp") + "/v2/Full-00000000-00000100-1"
	require.NoError(t, storage.PutBytes(ctx, stores.Bucket(testfixtures.EtcdBucket), snap, []byte("new")))
	testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsContinue(), "stopped at %s", stoppedAt)
	assert.Equal(t, snap, b.Status.Etcds[1].Snapshot)
}

// TestBackupWithoutObject is the backup command: the Backup is not stored in the cluster.
func TestBackupWithoutObject(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	target := &subbackup.Target{Store: stores.Bucket("cli"), Prefix: "manual", Key: testfixtures.Key}
	subs := subbackup.New(cl, stores, &subbackup.Destination{Fixed: target}, 0)
	b := &pmbackupv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: "cli", Namespace: testfixtures.Namespace}}

	testfixtures.Run(ctx, t, subs, b)
	tasks := &druidv1alpha1.EtcdOpsTaskList{}
	require.NoError(t, cl.List(ctx, tasks))
	require.Len(t, tasks.Items, 3)
	assert.Empty(t, tasks.Items[0].OwnerReferences)

	// the next round of the same command does not create more tasks
	testfixtures.Run(ctx, t, subs, b)
	require.NoError(t, cl.List(ctx, tasks))
	require.Len(t, tasks.Items, 3)

	testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
	testfixtures.Run(ctx, t, subs, b)
	require.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase, b.Status.Message)
	assert.Equal(t, []string{"manual/platform-mesh-system/cli.tar"}, stores.Bucket("cli").Keys())
}

// A run must not take the tasks of an earlier run with the same name: the Backup object was
// deleted and created again, or the command was run again.
func TestBackupDoesNotReuseTasksOfEarlierRun(t *testing.T) {
	for kind, uids := range map[string][2]types.UID{
		"object":  {"uid-first", "uid-second"},
		"command": {}, // a Backup of the command has no UID
	} {
		for _, state := range []druidv1alpha1.TaskState{druidv1alpha1.TaskStateSucceeded, druidv1alpha1.TaskStateFailed} {
			t.Run(kind+" "+string(state), func(t *testing.T) {
				ctx := context.Background()
				cl := testfixtures.Cluster(t)
				stores := &storage.MemoryFactory{}
				subs := newSubs(cl, stores)

				// the earlier run ends before its archive is written
				earlier := newBackup("daily")
				earlier.UID = uids[0]
				testfixtures.Run(ctx, t, subs, earlier)
				testfixtures.SimulateDruid(ctx, t, cl, stores, 100)
				old := setTaskStates(t, cl, state)

				b := newBackup("daily")
				b.UID = uids[1]
				res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
				require.True(t, res.IsStopWithRequeue(), "stopped at %s: %s", stoppedAt, b.Status.Message)

				tasks := &druidv1alpha1.EtcdOpsTaskList{}
				require.NoError(t, cl.List(ctx, tasks))
				require.Len(t, tasks.Items, 6, "the run has its own tasks")
				assert.Subset(t, tasks.Items, old, "the tasks of the earlier run are not changed")

				testfixtures.SimulateDruid(ctx, t, cl, stores, 200)
				testfixtures.Run(ctx, t, subs, b)
				require.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase, b.Status.Message)
				for _, e := range b.Status.Etcds {
					assert.Equal(t, testfixtures.StorePrefix(e.Name)+"/v2/Full-00000000-00000200-1", e.Snapshot)
				}
			})
		}
	}
}

// druid rejects a second unfinished task for an etcd. A run waits for the running task of an
// earlier run, and then takes its own snapshot.
func TestBackupWaitsForRunningTaskOfEarlierRun(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	subs := newSubs(cl, stores)
	testfixtures.Run(ctx, t, subs, newBackup("daily"))
	old := setTaskStates(t, cl, druidv1alpha1.TaskStateInProgress)

	b := newBackup("daily")
	res, stoppedAt := testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue(), "stopped at %s: %s", stoppedAt, b.Status.Message)
	tasks := &druidv1alpha1.EtcdOpsTaskList{}
	require.NoError(t, cl.List(ctx, tasks))
	require.Equal(t, old, tasks.Items, "no task is created or changed while the earlier ones run")

	setTaskStates(t, cl, druidv1alpha1.TaskStateSucceeded)
	res, stoppedAt = testfixtures.Run(ctx, t, subs, b)
	require.True(t, res.IsStopWithRequeue(), "stopped at %s: %s", stoppedAt, b.Status.Message)
	require.NoError(t, cl.List(ctx, tasks))
	require.Len(t, tasks.Items, 6, "the run has its own tasks")

	testfixtures.SimulateDruid(ctx, t, cl, stores, 200)
	testfixtures.Run(ctx, t, subs, b)
	require.Equal(t, pmbackupv1alpha1.PhaseCompleted, b.Status.Phase, b.Status.Message)
}

// setTaskStates sets the state of all EtcdOpsTasks and returns them.
func setTaskStates(t *testing.T, cl ctrlruntimeclient.Client, state druidv1alpha1.TaskState) []druidv1alpha1.EtcdOpsTask {
	t.Helper()
	tasks := &druidv1alpha1.EtcdOpsTaskList{}
	require.NoError(t, cl.List(context.Background(), tasks))
	for i := range tasks.Items {
		tasks.Items[i].Status.State = ptr.To(state)
		require.NoError(t, cl.Status().Update(context.Background(), &tasks.Items[i]))
	}
	require.NoError(t, cl.List(context.Background(), tasks))
	return tasks.Items
}

// When the status update fails, the next reconciliation starts from the stored Backup again. It
// takes the tasks it already created.
func TestBackupReusesTasksAfterLostStatusUpdate(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	subs := newSubs(cl, &storage.MemoryFactory{})
	stored := newBackup("daily")
	stored.UID = "uid-daily"

	first, second := stored.DeepCopy(), stored.DeepCopy()
	testfixtures.Run(ctx, t, subs, first)
	testfixtures.Run(ctx, t, subs, second)

	assert.Equal(t, first.Status.Etcds, second.Status.Etcds)
	tasks := &druidv1alpha1.EtcdOpsTaskList{}
	require.NoError(t, cl.List(ctx, tasks))
	assert.Len(t, tasks.Items, 3)
}

// A Backup that runs during an upgrade of the operator keeps the task names in its status.
func TestBackupKeepsStoredTaskNames(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	b := newBackup("daily")
	b.UID = "uid-daily"
	b.Status = pmbackupv1alpha1.BackupStatus{
		Phase:     pmbackupv1alpha1.PhaseRunning,
		StartTime: ptr.To(metav1.Now()),
		Archive:   "backups/platform-mesh-system/daily.tar",
		Etcds:     []pmbackupv1alpha1.EtcdSnapshot{{Name: "etcd-kcp", Task: "daily-etcd-kcp"}},
	}

	testfixtures.Run(ctx, t, newSubs(cl, &storage.MemoryFactory{}), b)

	tasks := &druidv1alpha1.EtcdOpsTaskList{}
	require.NoError(t, cl.List(ctx, tasks))
	require.Len(t, tasks.Items, 1)
	assert.Equal(t, "daily-etcd-kcp", tasks.Items[0].Name)
}

// Each run has its own task names, they are valid for a long backup name with a dot.
func TestBackupTaskNamesDifferByRun(t *testing.T) {
	ctx := context.Background()
	seen := map[string]bool{}
	for _, uid := range []types.UID{"uid-first", "uid-second"} {
		b := newBackup(strings.Repeat("a", 44) + "." + strings.Repeat("b", 60))
		b.UID = uid
		testfixtures.Run(ctx, t, newSubs(testfixtures.Cluster(t), &storage.MemoryFactory{}), b)

		require.Len(t, b.Status.Etcds, 3)
		for _, e := range b.Status.Etcds {
			assert.LessOrEqual(t, len(e.Task), 63, e.Task)
			assert.Empty(t, validation.IsDNS1123Subdomain(e.Task), e.Task)
			assert.False(t, seen[e.Task], "task name %s is used twice", e.Task)
			seen[e.Task] = true
		}
	}
}

func TestBackupDoesNotOverwrite(t *testing.T) {
	ctx := context.Background()
	cl := testfixtures.Cluster(t)
	stores := &storage.MemoryFactory{}
	require.NoError(t, storage.PutBytes(ctx, stores.Bucket(testfixtures.BackupBkt), "backups/platform-mesh-system/daily.tar", []byte("old")))

	b := newBackup("daily")
	res, _ := testfixtures.Run(ctx, t, newSubs(cl, stores), b)
	assert.True(t, res.IsStop())
	assert.Equal(t, "a backup already exists at backups/platform-mesh-system/daily.tar", b.Status.Message)
}

func TestTaskName(t *testing.T) {
	assert.Equal(t, "daily-etcd-kcp", subbackup.TaskName("daily", "etcd-kcp"))
	long := subbackup.TaskName("a-very-long-backup-name-that-goes-on-and-on-and-on-and-on", "etcd-kcp-triton")
	assert.LessOrEqual(t, len(long), 63)
	assert.True(t, strings.HasSuffix(long, "-etcd-kcp-triton"), long)

	root := subbackup.TaskName("daily", "etcd-a-very-long-name-of-the-shard-kcp-root")
	triton := subbackup.TaskName("daily", "etcd-a-very-long-name-of-the-shard-kcp-triton")
	assert.NotEqual(t, root, triton)
	assert.LessOrEqual(t, len(triton), 63)

	// a backup name that is cut at a dot
	for n := 30; n < 63; n++ {
		dotted := subbackup.TaskName(strings.Repeat("a", n)+".b", "etcd-kcp")
		assert.Empty(t, validation.IsDNS1123Subdomain(dotted), dotted)
	}
}
