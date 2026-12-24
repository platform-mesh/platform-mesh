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

package broadcaster_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/pkg/broadcaster"
)

type event struct {
	key   string
	value int
}

func newBroadcaster() *broadcaster.Broadcaster[string, event] {
	return broadcaster.New(func(e event) string { return e.key })
}

func receive(t *testing.T, ch <-chan event) event {
	t.Helper()
	select {
	case msg, ok := <-ch:
		require.True(t, ok, "channel closed")
		return msg
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for message")
	}
	return event{}
}

func assertNoMessage(t *testing.T, ch <-chan event) {
	t.Helper()
	select {
	case msg := <-ch:
		t.Fatalf("unexpected message %+v", msg)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSubscribeAndPublish(t *testing.T) {
	b := newBroadcaster()
	ctx := t.Context()

	ch1 := b.Subscribe(ctx)
	ch2 := b.Subscribe(ctx)
	require.Equal(t, 2, b.SubscriberCount())

	b.Publish(ctx, event{key: "a", value: 1})

	for _, ch := range []<-chan event{ch1, ch2} {
		assert.Equal(t, event{key: "a", value: 1}, receive(t, ch))
	}
}

func TestSubscribe_ContextCancellation(t *testing.T) {
	b := newBroadcaster()
	ctx, cancel := context.WithCancel(context.Background())

	ch := b.Subscribe(ctx)
	require.Equal(t, 1, b.SubscriberCount())

	cancel()

	assert.Eventually(t, func() bool {
		return b.SubscriberCount() == 0
	}, time.Second, 5*time.Millisecond)

	_, ok := <-ch
	assert.False(t, ok, "channel should be closed after context cancellation")
}

func TestSubscribe_CancelWhileSending(t *testing.T) {
	b := newBroadcaster()
	ctx, cancel := context.WithCancel(context.Background())

	ch := b.Subscribe(ctx)
	b.Publish(ctx, event{key: "a", value: 1})
	b.Publish(ctx, event{key: "b", value: 1})

	// Nobody reads, so the subscriber waits to send. Cancel must still end it.
	cancel()

	assert.Eventually(t, func() bool {
		return b.SubscriberCount() == 0
	}, time.Second, 5*time.Millisecond)

	for range ch {
	}
}

func TestPublish_NonBlocking(t *testing.T) {
	b := newBroadcaster()
	ctx := t.Context()

	ch := b.Subscribe(ctx)

	done := make(chan struct{})
	go func() {
		for i := range 1000 {
			b.Publish(ctx, event{key: fmt.Sprintf("k%d", i%10), value: i})
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Publish blocked on slow consumer")
	}

	latest := map[string]int{}
	for len(latest) < 10 || latest["k0"] != 990 || latest["k9"] != 999 {
		msg := receive(t, ch)
		latest[msg.key] = msg.value
	}
	for i := range 10 {
		assert.Equal(t, 990+i, latest[fmt.Sprintf("k%d", i)])
	}
}

// A subscriber that does not read while two keys are published receives
// both. Before, the second message was dropped.
func TestPublish_SlowSubscriberGetsEveryKey(t *testing.T) {
	b := newBroadcaster()
	ctx := t.Context()

	ch := b.Subscribe(ctx)

	b.Publish(ctx, event{key: "sample-one", value: 1})
	b.Publish(ctx, event{key: "sample-two", value: 1})
	b.Publish(ctx, event{key: "sample-three", value: 1})

	got := map[string]bool{}
	for range 3 {
		got[receive(t, ch).key] = true
	}
	assert.Equal(t, map[string]bool{"sample-one": true, "sample-two": true, "sample-three": true}, got)
	assertNoMessage(t, ch)
}

// For one key, the subscriber ends with the latest message.
func TestPublish_LatestMessagePerKeyWins(t *testing.T) {
	b := newBroadcaster()
	ctx := t.Context()

	ch := b.Subscribe(ctx)

	for i := 1; i <= 5; i++ {
		b.Publish(ctx, event{key: "a", value: i})
	}

	var last event
	for last.value != 5 {
		msg := receive(t, ch)
		require.Equal(t, "a", msg.key)
		require.Greater(t, msg.value, last.value, "messages for one key must stay in order")
		last = msg
	}
	assertNoMessage(t, ch)
}
