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

// Package schedule has the subroutines of the BackupSchedule controller. They run in order:
// Schedule, Cleanup.
package schedule

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/robfig/cron/v3"

	pmbackupv1alpha1 "go.platform-mesh.io/apis/backup/v1alpha1"
	subbackup "go.platform-mesh.io/backup-operator/pkg/subroutines/backup"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const suspended = "suspended"

// maxMissed limits the search for the last missed run, a schedule of every minute after a week down is about 10000.
const maxMissed = 100000

// New returns the subroutines of the BackupSchedule controller. now is time.Now, or a fixed clock in tests.
func New(cl ctrlruntimeclient.Client, dest *subbackup.Destination, now func() time.Time) []subroutines.Subroutine {
	return []subroutines.Subroutine{
		&Schedule{cl: cl, now: now},
		&Cleanup{cl: cl, dest: dest},
	}
}

// BackupName is the name of the Backup that a schedule creates for the run at t.
func BackupName(schedule string, t time.Time) string {
	return schedule + "-" + t.UTC().Format("20060102-1504")
}

// Schedule creates a Backup when a run is due. When the Backup of the run before still runs, the run is skipped.
type Schedule struct {
	cl  ctrlruntimeclient.Client
	now func() time.Time
}

func (s *Schedule) GetName() string { return "Schedule" }

func (s *Schedule) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	bs := obj.(*pmbackupv1alpha1.BackupSchedule)
	sched, err := cron.ParseStandard(bs.Spec.Schedule)
	if err != nil {
		bs.Status.Message = fmt.Sprintf("invalid schedule %q: %v", bs.Spec.Schedule, err)
		return subroutines.Stop(bs.Status.Message), nil
	}
	now := s.now().UTC()
	untilNext := sched.Next(now).Sub(now) + time.Second
	if bs.Spec.Suspend {
		bs.Status.Message = suspended
		return subroutines.Skip(suspended), nil
	}
	if bs.Status.Message == suspended {
		bs.Status.Message = ""
	}

	since := bs.CreationTimestamp.Time
	if bs.Status.LastScheduleTime != nil {
		since = bs.Status.LastScheduleTime.Time
	}
	due, ok := lastRun(sched, since, now)
	if !ok {
		return subroutines.OKWithRequeue(untilNext), nil
	}

	backups, err := owned(ctx, s.cl, bs)
	if err != nil {
		return subroutines.OK(), err
	}
	name := BackupName(bs.Name, due)
	for _, b := range backups {
		if b.Name != name && !b.Status.Phase.IsFinished() {
			bs.Status.LastScheduleTime = &metav1.Time{Time: due}
			bs.Status.Message = fmt.Sprintf("run at %s skipped, backup %s still runs", due.Format(time.RFC3339), b.Name)
			return subroutines.OKWithRequeue(untilNext), nil
		}
	}

	b := &pmbackupv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: bs.Namespace,
			Labels:    map[string]string{pmbackupv1alpha1.ScheduleLabel: bs.Name},
		},
		Spec: pmbackupv1alpha1.BackupSpec{StorageRef: bs.Spec.StorageRef},
	}
	if err := controllerutil.SetControllerReference(bs, b, s.cl.Scheme()); err != nil {
		return subroutines.OK(), err
	}
	// The name is the same for the same run, so a run is not taken twice when the status update failed.
	if err := s.cl.Create(ctx, b); err != nil && !apierrors.IsAlreadyExists(err) {
		return subroutines.OK(), fmt.Errorf("creating backup %s: %w", name, err)
	}
	bs.Status.LastScheduleTime = &metav1.Time{Time: due}
	bs.Status.LastBackup = name
	bs.Status.Message = "created backup " + name
	return subroutines.OKWithRequeue(untilNext), nil
}

// lastRun is the last time of sched after since and not after now. Missed runs before it are not taken.
func lastRun(sched cron.Schedule, since, now time.Time) (time.Time, bool) {
	var last time.Time
	for i, t := 0, sched.Next(since); !t.After(now) && i < maxMissed; i, t = i+1, sched.Next(t) {
		last = t
	}
	return last, !last.IsZero()
}

// owned lists the Backups of the schedule, newest first.
func owned(ctx context.Context, cl ctrlruntimeclient.Client, bs *pmbackupv1alpha1.BackupSchedule) ([]pmbackupv1alpha1.Backup, error) {
	list := &pmbackupv1alpha1.BackupList{}
	if err := cl.List(ctx, list, ctrlruntimeclient.InNamespace(bs.Namespace),
		ctrlruntimeclient.MatchingLabels{pmbackupv1alpha1.ScheduleLabel: bs.Name}); err != nil {
		return nil, fmt.Errorf("listing backups: %w", err)
	}
	out := make([]pmbackupv1alpha1.Backup, 0, len(list.Items))
	for _, b := range list.Items {
		if metav1.IsControlledBy(&b, bs) {
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(a, b pmbackupv1alpha1.Backup) int {
		if c := b.CreationTimestamp.Compare(a.CreationTimestamp.Time); c != 0 {
			return c
		}
		return cmp.Compare(b.Name, a.Name)
	})
	return out, nil
}

// Cleanup sets the last successful time and deletes the Backups over the history limits, first the archive,
// then the Backup.
type Cleanup struct {
	cl   ctrlruntimeclient.Client
	dest *subbackup.Destination
}

func (c *Cleanup) GetName() string { return "Cleanup" }

func (c *Cleanup) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	bs := obj.(*pmbackupv1alpha1.BackupSchedule)
	backups, err := owned(ctx, c.cl, bs)
	if err != nil {
		return subroutines.OK(), err
	}
	keep := map[pmbackupv1alpha1.Phase]int32{
		pmbackupv1alpha1.PhaseCompleted: ptr.Deref(bs.Spec.SuccessfulBackupsHistoryLimit, 7),
		pmbackupv1alpha1.PhaseFailed:    ptr.Deref(bs.Spec.FailedBackupsHistoryLimit, 3),
	}
	seen := map[pmbackupv1alpha1.Phase]int32{}
	for i := range backups {
		b := &backups[i]
		phase := b.Status.Phase
		if !phase.IsFinished() {
			continue
		}
		if phase == pmbackupv1alpha1.PhaseCompleted && b.Status.CompletionTime != nil &&
			(bs.Status.LastSuccessfulTime == nil || b.Status.CompletionTime.After(bs.Status.LastSuccessfulTime.Time)) {
			bs.Status.LastSuccessfulTime = b.Status.CompletionTime.DeepCopy()
		}
		seen[phase]++
		if seen[phase] <= keep[phase] || b.DeletionTimestamp != nil {
			continue
		}
		if err := c.delete(ctx, b); err != nil {
			return subroutines.OK(), fmt.Errorf("deleting old backup %s: %w", b.Name, err)
		}
	}
	return subroutines.OK(), nil
}

func (c *Cleanup) delete(ctx context.Context, b *pmbackupv1alpha1.Backup) error {
	if b.Status.Archive != "" {
		target, err := c.dest.For(ctx, b)
		if err != nil {
			return err
		}
		if err := target.Store.Delete(ctx, b.Status.Archive); err != nil {
			return fmt.Errorf("deleting archive %s: %w", b.Status.Archive, err)
		}
	}
	return ctrlruntimeclient.IgnoreNotFound(c.cl.Delete(ctx, b))
}
