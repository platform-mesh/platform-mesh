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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"

	druidv1alpha1 "github.com/gardener/etcd-druid/api/core/v1alpha1"

	archivev1alpha1 "go.platform-mesh.io/apis/backup/archive/v1alpha1"
	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"
	"go.platform-mesh.io/backup-operator/pkg/archive"
	"go.platform-mesh.io/backup-operator/pkg/kcp"
	"go.platform-mesh.io/backup-operator/pkg/manifest"
	"go.platform-mesh.io/backup-operator/pkg/pki"
	"go.platform-mesh.io/backup-operator/pkg/storage"
	"go.platform-mesh.io/subroutines"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Archive collects the kcp PKI and streams it with the etcd snapshots into one archive object.
// The object only exists when the upload is complete, and an existing object is not replaced.
type Archive struct {
	cl     ctrlruntimeclient.Client
	stores storage.Factory
	dest   *Destination
}

func (a *Archive) GetName() string { return "Archive" }

func (a *Archive) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	b := obj.(*pmbackupv1alpha1.Backup)

	bundle, err := pki.Collect(ctx, a.cl, b.Namespace)
	if err != nil {
		return fail(b, err.Error())
	}
	plain, err := json.Marshal(bundle)
	if err != nil {
		return subroutines.OK(), err
	}
	topology, err := kcp.Topology(ctx, a.cl, b.Namespace)
	if err != nil {
		return subroutines.OK(), err
	}
	target, err := a.dest.For(ctx, b)
	if errors.As(err, &invalidStorage{}) {
		return fail(b, err.Error())
	}
	if err != nil {
		return subroutines.OK(), err
	}

	mf := &archivev1alpha1.Manifest{
		TypeMeta:  archivev1alpha1.NewManifest().TypeMeta,
		Backup:    b.Name,
		Namespace: b.Namespace,
		CreatedAt: metav1.NewTime(b.Status.StartTime.UTC()),
		Topology:  topology,
		PKI: archivev1alpha1.PKI{
			Size:         int64(len(plain)),
			Secrets:      len(bundle.Secrets),
			Certificates: len(bundle.Certificates) + len(bundle.Issuers),
		},
	}
	pr, pw := io.Pipe()
	written := make(chan error, 1)
	go func() {
		err := a.write(ctx, b, archive.NewWriter(pw, target.Key), mf, plain)
		_ = pw.CloseWithError(err)
		written <- err
	}()
	err = target.Store.PutIfAbsent(ctx, b.Status.Archive, pr)
	_ = pr.CloseWithError(fmt.Errorf("upload stopped: %w", err))
	werr := <-written
	if errors.Is(err, storage.ErrExists) {
		// Give up the key: this upload did not create the object, and the schedule cleanup deletes
		// status.archive of failed backups too.
		key := b.Status.Archive
		b.Status.Archive = ""
		return fail(b, "a backup already exists at "+key)
	}
	if werr != nil {
		return subroutines.OK(), werr
	}
	if err != nil {
		return subroutines.OK(), fmt.Errorf("uploading archive: %w", err)
	}

	now := metav1.Now()
	b.Status.Phase = pmbackupv1alpha1.PhaseCompleted
	b.Status.CompletionTime = &now
	b.Status.Secrets = mf.PKI.Secrets
	b.Status.Certificates = mf.PKI.Certificates
	b.Status.Message = fmt.Sprintf("backup of %d etcd clusters and %d secrets completed", len(mf.Etcds), mf.PKI.Secrets)
	return subroutines.OK(), nil
}

func (a *Archive) write(ctx context.Context, b *pmbackupv1alpha1.Backup, w *archive.Writer, mf *archivev1alpha1.Manifest, pkiData []byte) error {
	sum, err := w.Add(manifest.PKIEntry, bytes.NewReader(pkiData), int64(len(pkiData)))
	if err != nil {
		return err
	}
	mf.PKI.SHA256 = sum

	for _, s := range b.Status.Etcds {
		etcd := &druidv1alpha1.Etcd{}
		if err := a.cl.Get(ctx, types.NamespacedName{Namespace: b.Namespace, Name: s.Name}, etcd); err != nil {
			return err
		}
		src, prefix, err := a.stores.ForEtcd(ctx, a.cl, etcd)
		if err != nil {
			return err
		}
		e := archivev1alpha1.Etcd{Name: s.Name, StorePrefix: prefix, Snapshot: path.Base(s.Snapshot), Size: s.Size}
		r, err := src.Get(ctx, s.Snapshot)
		if err != nil {
			return fmt.Errorf("reading snapshot of %s: %w", s.Name, err)
		}
		e.SHA256, err = w.Add(e.Entry(), r, s.Size)
		_ = r.Close()
		if err != nil {
			return err
		}
		mf.Etcds = append(mf.Etcds, e)
	}
	return w.Close(mf)
}
