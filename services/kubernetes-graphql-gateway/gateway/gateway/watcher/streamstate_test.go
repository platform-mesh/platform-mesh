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

package watcher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestStreamStateReady(t *testing.T) {
	now := time.Unix(0, 0)
	s := &StreamState{now: func() time.Time { return now }}
	grace := 10 * time.Minute

	assert.Error(t, s.Ready(grace), "never connected")

	s.SetConnected(true)
	assert.NoError(t, s.Ready(grace), "connected")
	assert.True(t, s.Connected())

	s.SetConnected(false)
	assert.Error(t, s.Ready(grace), "dropped before any schema arrived")

	s.SetConnected(true)
	s.MarkSynced()
	s.SetConnected(false)
	now = now.Add(grace - time.Second)
	assert.NoError(t, s.Ready(grace), "disconnected within grace after a sync")

	now = now.Add(2 * time.Second)
	assert.Error(t, s.Ready(grace), "disconnected for longer than grace")

	s.SetConnected(true)
	assert.NoError(t, s.Ready(grace), "reconnected")

	// Repeated failed reconnects must not move the disconnect time forward.
	s.SetConnected(false)
	disconnected := now
	now = now.Add(grace / 2)
	s.SetConnected(false)
	now = disconnected.Add(grace + time.Second)
	assert.Error(t, s.Ready(grace))

	zero := &StreamState{}
	zero.SetConnected(true)
	zero.MarkSynced()
	zero.SetConnected(false)
	assert.Error(t, zero.Ready(0), "zero grace never tolerates a disconnect")
}

// A long, healthy stream without any message (e.g. to a restarted listener
// that has no schemas yet) restarts the grace period when it drops, so all
// replicas do not become unready at once.
func TestStreamStateQuietStableStreamRestartsGrace(t *testing.T) {
	now := time.Unix(0, 0)
	s := &StreamState{now: func() time.Time { return now }}
	grace := 10 * time.Minute

	s.SetConnected(true)
	s.MarkSynced()
	s.SetConnected(false)

	now = now.Add(time.Minute)
	s.SetConnected(true)
	now = now.Add(30 * time.Minute) // connected, but no events
	s.SetConnected(false)
	assert.NoError(t, s.Ready(grace), "the end of a stable stream starts a new grace period")

	now = now.Add(grace + time.Second)
	assert.Error(t, s.Ready(grace))
}

// After a sync, reconnects that are accepted but drop before any message
// must not restart the grace period.
func TestStreamStateFailingReconnectsDoNotExtendGrace(t *testing.T) {
	now := time.Unix(0, 0)
	s := &StreamState{now: func() time.Time { return now }}
	grace := 10 * time.Minute

	s.SetConnected(true)
	s.MarkSynced()
	s.SetConnected(false)

	for range 30 { // 30 retries, 30s apart = 15 minutes
		now = now.Add(30 * time.Second)
		s.SetConnected(true)
		s.SetConnected(false)
	}
	assert.Error(t, s.Ready(grace), "grace must count from the end of the last working stream")

	s.SetConnected(true)
	s.MarkSynced()
	s.SetConnected(false)
	assert.NoError(t, s.Ready(grace), "a working stream starts a new grace period")
}
