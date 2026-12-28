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

// Package backup has the subroutines of the Backup controller. They run in order:
// Start, Preflight, EtcdSnapshot, Archive. The backup command runs them too.
package backup

import (
	"context"
	"errors"
	"fmt"
	"time"

	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"
	"go.platform-mesh.io/backup-operator/pkg/crypto"
	"go.platform-mesh.io/backup-operator/pkg/storage"
	"go.platform-mesh.io/subroutines"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const waitInterval = 5 * time.Second

// Target is where the archive of a backup is written, with its encryption key.
type Target struct {
	Store  storage.Store
	Prefix string
	Key    []byte
}

// Destination finds the Target of a Backup. The backup command sets Fixed, the controller
// reads the BackupStorage of spec.storageRef.
type Destination struct {
	Fixed    *Target
	cl       ctrlruntimeclient.Client
	newStore func(storage.S3Config) (storage.Store, error)
}

// FromBackupStorage reads spec.storageRef. newStore is storage.NewS3, or a memory store in tests.
func FromBackupStorage(cl ctrlruntimeclient.Client, newStore func(storage.S3Config) (storage.Store, error)) *Destination {
	return &Destination{cl: cl, newStore: newStore}
}

// invalidStorage is a problem in the BackupStorage that a retry does not fix.
type invalidStorage struct{ msg string }

func (e invalidStorage) Error() string { return e.msg }

// For returns the Target of b. Errors of the API server are returned as they are, so they are retried.
func (d *Destination) For(ctx context.Context, b *pmbackupv1alpha1.Backup) (*Target, error) {
	if d.Fixed != nil {
		return d.Fixed, nil
	}
	bs := &pmbackupv1alpha1.BackupStorage{}
	if err := d.get(ctx, b.Namespace, b.Spec.StorageRef.Name, bs, "backupstorage"); err != nil {
		return nil, err
	}
	creds := &corev1.Secret{}
	if err := d.get(ctx, b.Namespace, bs.Spec.CredentialsSecretRef.Name, creds, "credentials secret"); err != nil {
		return nil, err
	}
	keySecret := &corev1.Secret{}
	if err := d.get(ctx, b.Namespace, bs.Spec.EncryptionKeySecretRef.Name, keySecret, "encryption key secret"); err != nil {
		return nil, err
	}
	key := keySecret.Data["key"]
	if len(key) != crypto.KeySize {
		return nil, invalidStorage{fmt.Sprintf("encryption key secret %s: key must be %d bytes, got %d", keySecret.Name, crypto.KeySize, len(key))}
	}
	s, err := d.newStore(storage.S3Config{
		Endpoint:        bs.Spec.Endpoint,
		Region:          bs.Spec.Region,
		Bucket:          bs.Spec.Bucket,
		AccessKeyID:     string(creds.Data["accessKeyID"]),
		SecretAccessKey: string(creds.Data["secretAccessKey"]),
		ForcePathStyle:  bs.Spec.ForcePathStyle,
	})
	if err != nil {
		return nil, invalidStorage{fmt.Sprintf("backupstorage %s: %v", bs.Name, err)}
	}
	return &Target{Store: s, Prefix: bs.Spec.Prefix, Key: key}, nil
}

func (d *Destination) get(ctx context.Context, namespace, name string, obj ctrlruntimeclient.Object, what string) error {
	err := d.cl.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, obj)
	if apierrors.IsNotFound(err) {
		return invalidStorage{fmt.Sprintf("%s %s not found", what, name)}
	}
	if err != nil {
		return fmt.Errorf("getting %s %s: %w", what, name, err)
	}
	return nil
}

// New returns the subroutines of the Backup controller. timeout is used when the Backup has no
// spec.timeout, 0 means no timeout.
func New(cl ctrlruntimeclient.Client, stores storage.Factory, dest *Destination, timeout time.Duration) []subroutines.Subroutine {
	return []subroutines.Subroutine{
		&Start{timeout: timeout},
		&withDeadline{Processor: &Preflight{cl: cl, dest: dest}, timeout: timeout},
		&withDeadline{Processor: &EtcdSnapshot{cl: cl, stores: stores}, timeout: timeout},
		&withDeadline{Processor: &Archive{cl: cl, stores: stores, dest: dest}, timeout: timeout},
	}
}

// timeoutOf is spec.timeout, or the default of the operator or command.
func timeoutOf(b *pmbackupv1alpha1.Backup, def time.Duration) time.Duration {
	if b.Spec.Timeout != nil {
		return b.Spec.Timeout.Duration
	}
	return def
}

func timedOut(b *pmbackupv1alpha1.Backup, timeout time.Duration) (subroutines.Result, error) {
	return fail(b, fmt.Sprintf("backup timed out after %s: %s", timeout, b.Status.Message))
}

// withDeadline runs a subroutine with a context that ends at start time + timeout, so a stuck
// call like an S3 upload is cancelled.
type withDeadline struct {
	subroutines.Processor
	timeout time.Duration
}

func (w *withDeadline) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	b := obj.(*pmbackupv1alpha1.Backup)
	timeout := timeoutOf(b, w.timeout)
	if timeout <= 0 || b.Status.StartTime == nil {
		return w.Processor.Process(ctx, obj)
	}
	ctx, cancel := context.WithDeadline(ctx, b.Status.StartTime.Add(timeout))
	defer cancel()
	res, err := w.Processor.Process(ctx, obj)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && b.Status.Phase != pmbackupv1alpha1.PhaseCompleted {
		return timedOut(b, timeout)
	}
	return res, err
}

// fail ends the backup. It is not retried. It clears status.archive: the object at that key can be of
// another run with the same name, and the schedule cleanup deletes status.archive of failed backups
// too. An archive that this backup did upload, before a failed status update, is left behind.
func fail(b *pmbackupv1alpha1.Backup, msg string) (subroutines.Result, error) {
	now := metav1.Now()
	b.Status.Phase = pmbackupv1alpha1.PhaseFailed
	b.Status.Message = msg
	b.Status.CompletionTime = &now
	b.Status.Archive = ""
	return subroutines.Stop(msg), nil
}

// Start marks the backup as running, skips everything when it is finished, and fails it
// after the timeout.
type Start struct {
	timeout time.Duration
}

func (s *Start) GetName() string { return "Start" }

func (s *Start) Process(_ context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	b := obj.(*pmbackupv1alpha1.Backup)
	if b.Status.Phase.IsFinished() {
		return subroutines.SkipAll(b.Status.Phase == pmbackupv1alpha1.PhaseCompleted, b.Status.Message), nil
	}
	if b.Status.Phase == "" || b.Status.Phase == pmbackupv1alpha1.PhasePending {
		now := metav1.Now()
		b.Status.Phase = pmbackupv1alpha1.PhaseRunning
		b.Status.StartTime = &now
		b.Status.Message = "backup started"
	}
	if timeout := timeoutOf(b, s.timeout); timeout > 0 && b.Status.StartTime != nil && time.Since(b.Status.StartTime.Time) > timeout {
		return timedOut(b, timeout)
	}
	return subroutines.OK(), nil
}
