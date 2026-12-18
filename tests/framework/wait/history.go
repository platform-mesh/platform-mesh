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

package wait

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// History is every state an object went through, as a watch delivered them.
// It tells what polling cannot: polling misses a state that lasts shorter
// than a tick, such as an object that is Ready for a moment before one of
// its controllers gets to it.
type History struct {
	name string

	mu     sync.Mutex
	states []state
	closed bool
}

// state is the part of an object a History keeps.
type state struct {
	conditions []metav1.Condition
	deleting   bool
}

func (s state) ready() bool { return meta.IsStatusConditionTrue(s.conditions, "Ready") }

// Record starts the History of the object name of the kind of list, read
// through cl, until t ends. Call it before the object is created, so that no
// state is missed.
func Record(t testing.TB, cl ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, name string) *History {
	t.Helper()
	h := &History{name: name}
	ctx := t.Context()
	w, err := cl.Watch(ctx, list, ctrlruntimeclient.MatchingFields{"metadata.name": name})
	require.NoError(t, err, "watching %s", name)
	go func() {
		defer w.Stop()
		for ev := range w.ResultChan() {
			obj, ok := ev.Object.(ctrlruntimeclient.Object)
			if !ok || ev.Type == watch.Deleted || ev.Type == watch.Bookmark {
				continue
			}
			conds, err := conditionsOf(obj)
			if err != nil {
				continue
			}
			h.mu.Lock()
			h.states = append(h.states, state{conditions: slices.Clone(conds), deleting: !obj.GetDeletionTimestamp().IsZero()})
			h.mu.Unlock()
		}
		if ctx.Err() == nil {
			h.mu.Lock()
			h.closed = true
			h.mu.Unlock()
		}
	}()
	return h
}

// CheckHandover returns an error unless the object became Ready and was
// handed over cleanly: whenever it was Ready, every condition it had was
// True and the required ones were among them, and it stayed Ready until it
// was deleted. The required conditions are those of controllers other than
// the one that sets Ready, which may not have reported at all yet.
func (h *History) CheckHandover(required ...string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return fmt.Errorf("the watch of %s ended early, so states may be missing", h.name)
	}
	wasReady := false
	for i, s := range h.states {
		at := fmt.Sprintf("state %d of %d:\n%s", i+1, len(h.states), Conditions(s.conditions))
		if s.deleting {
			break
		}
		if !s.ready() {
			if wasReady {
				return fmt.Errorf("%s was Ready and then was not, %s", h.name, at)
			}
			continue
		}
		wasReady = true
		for _, c := range s.conditions {
			if c.Status != metav1.ConditionTrue {
				return fmt.Errorf("%s was Ready while %s was not True, %s", h.name, c.Type, at)
			}
		}
		for _, typ := range required {
			if !meta.IsStatusConditionTrue(s.conditions, typ) {
				return fmt.Errorf("%s was Ready before %s was reported, %s", h.name, typ, at)
			}
		}
	}
	if !wasReady {
		return fmt.Errorf("%s was never Ready in %d states", h.name, len(h.states))
	}
	return nil
}

// CheckNeverReady returns an error if the object was Ready in any state.
func (h *History) CheckNeverReady() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return fmt.Errorf("the watch of %s ended early, so states may be missing", h.name)
	}
	for i, s := range h.states {
		if s.ready() {
			return fmt.Errorf("%s was Ready, state %d of %d:\n%s", h.name, i+1, len(h.states), Conditions(s.conditions))
		}
	}
	return nil
}
