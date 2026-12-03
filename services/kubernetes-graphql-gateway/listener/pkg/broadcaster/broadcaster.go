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

package broadcaster

import (
	"context"
	"sync"

	"k8s.io/client-go/util/workqueue"
)

// Broadcaster is a generic pub/sub mechanism that broadcasts messages to all subscribers.
//
// Every message has a key. A subscriber that reads slower than messages are
// published does not lose messages: for each key it keeps the latest message
// that it has not received yet. Publish never blocks on a subscriber.
type Broadcaster[K comparable, T any] struct {
	mu          sync.RWMutex
	key         func(T) K
	subscribers map[*subscriber[K, T]]struct{}
}

// subscriber queues the keys with undelivered messages in a workqueue. The
// workqueue keeps each queued key once, in the order of the first add, and
// its Get blocks until a key is queued or the queue shuts down. latest holds
// the newest message for each queued key.
type subscriber[K comparable, T any] struct {
	queue  workqueue.TypedInterface[K]
	mu     sync.Mutex
	latest map[K]T
}

// New creates a new Broadcaster instance. key returns the key of a message.
// A newer message replaces an undelivered older message with the same key.
func New[K comparable, T any](key func(T) K) *Broadcaster[K, T] {
	return &Broadcaster[K, T]{
		key:         key,
		subscribers: make(map[*subscriber[K, T]]struct{}),
	}
}

// Subscribe registers a new subscriber and returns a channel that receives broadcasts.
// The subscription is automatically cleaned up when the context is cancelled,
// and the channel is then closed.
func (b *Broadcaster[K, T]) Subscribe(ctx context.Context) <-chan T {
	sub := &subscriber[K, T]{
		queue:  workqueue.NewTyped[K](),
		latest: make(map[K]T),
	}
	out := make(chan T)

	b.mu.Lock()
	b.subscribers[sub] = struct{}{}
	b.mu.Unlock()

	go func() {
		<-ctx.Done()
		sub.queue.ShutDown()
	}()

	go func() {
		defer func() {
			b.mu.Lock()
			delete(b.subscribers, sub)
			b.mu.Unlock()
			close(out)
		}()

		for {
			k, shutdown := sub.queue.Get()
			if shutdown {
				return
			}
			// Done before take: a publish for k after this point queues k again
			// in publish order, before any key published later. A publish before
			// this point is in latest and goes out with this delivery.
			sub.queue.Done(k)
			msg, ok := sub.take(k)
			if !ok {
				// An earlier delivery of k already carried this message.
				continue
			}
			select {
			case out <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()

	return out
}

// Publish sends a message to all current subscribers.
// It does not block: a slow subscriber gets the latest message for each key.
func (b *Broadcaster[K, T]) Publish(_ context.Context, data T) {
	k := b.key(data)

	b.mu.RLock()
	defer b.mu.RUnlock()

	for sub := range b.subscribers {
		sub.add(k, data)
	}
}

// SubscriberCount returns the current number of active subscribers.
func (b *Broadcaster[K, T]) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subscribers)
}

func (s *subscriber[K, T]) add(k K, data T) {
	s.mu.Lock()
	s.latest[k] = data
	s.mu.Unlock()
	s.queue.Add(k)
}

// take removes and returns the latest message for k. It returns false when
// there is no message: a publish can store a message and queue k after Done
// and before take, so this delivery sends it and the queued k finds nothing.
func (s *subscriber[K, T]) take(k K) (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msg, ok := s.latest[k]
	delete(s.latest, k)
	return msg, ok
}
