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
	"errors"
	"sync"
	"time"
)

// stableConnection is how long a stream must stay connected to count as
// working even if it delivered no message, e.g. to a listener without
// schemas. Streams that are rejected after the TLS 1.3 handshake drop within
// milliseconds.
const stableConnection = 10 * time.Second

// StreamState tracks the connection of the gRPC schema stream for the
// readiness check.
type StreamState struct {
	mu          sync.Mutex
	connected   bool
	connectedAt time.Time
	// received is true once the current connection delivered a message.
	received       bool
	synced         bool
	disconnectedAt time.Time
	now            func() time.Time
}

// SetConnected records a connect or disconnect of the stream.
func (s *StreamState) SetConnected(connected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	switch {
	case connected:
		s.received = false
		s.connectedAt = now
	case s.connected && (s.received || now.Sub(s.connectedAt) >= stableConnection):
		// Only the end of a stream that worked starts the grace period: one
		// that delivered a message or stayed connected for a while.
		// Reconnects that are accepted and dropped right away (e.g. a client
		// certificate rejected after the TLS 1.3 handshake) must not restart
		// it, or a gateway that can no longer get schemas would stay ready
		// forever.
		s.disconnectedAt = now
	}
	s.connected = connected
}

// MarkSynced records that a schema event was received over the stream.
// Only then is there something worth serving after a disconnect. A stream
// that is accepted and then dropped right away (e.g. a client certificate
// rejected after the TLS 1.3 handshake) never marks the state as synced.
func (s *StreamState) MarkSynced() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.synced = true
	s.received = true
}

// Connected reports whether the stream is currently connected.
func (s *StreamState) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected
}

// Ready reports nil while the stream is connected, or while it has been
// disconnected for less than grace after schemas were received. The gateway
// then keeps serving the schemas it already has, so a listener restart or
// rollout does not take every gateway replica out of service at once. A
// disconnected gateway that never received a schema is not ready.
func (s *StreamState) Ready(grace time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.connected:
		return nil
	case !s.synced:
		return errors.New("gRPC stream not connected")
	case s.clock().Sub(s.disconnectedAt) < grace:
		return nil
	default:
		return errors.New("gRPC stream disconnected for longer than the grace period")
	}
}

func (s *StreamState) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}
