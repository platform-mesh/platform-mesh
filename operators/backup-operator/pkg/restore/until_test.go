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

package restore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type check struct {
	done bool
	msg  string
	err  error
}

func TestUntil(t *testing.T) {
	errBoom := errors.New("boom")
	waiting := check{msg: "waiting for kcp"}
	noWait := func(context.Context) error { return nil }

	tests := map[string]struct {
		cancelled bool
		timeout   time.Duration
		// wait is the Wait of the options, nil uses the default that waits for the context.
		wait    func(context.Context) error
		checks  []check
		waits   int
		wantErr error
		msg     string
	}{
		"wait is cancelled": {
			wait:    func(context.Context) error { return context.Canceled },
			checks:  []check{waiting},
			waits:   1,
			wantErr: context.Canceled,
			msg:     "context canceled, last state: waiting for kcp",
		},
		"wait is cancelled with a wrapped error": {
			wait:    func(context.Context) error { return fmt.Errorf("sleeping: %w", context.Canceled) },
			checks:  []check{waiting},
			waits:   1,
			wantErr: context.Canceled,
			msg:     "sleeping: context canceled, last state: waiting for kcp",
		},
		"wait times out": {
			wait:    func(context.Context) error { return context.DeadlineExceeded },
			checks:  []check{waiting},
			waits:   1,
			wantErr: context.DeadlineExceeded,
			msg:     "timeout: context deadline exceeded, last state: waiting for kcp",
		},
		"wait fails": {
			wait:    func(context.Context) error { return errBoom },
			checks:  []check{waiting},
			waits:   1,
			wantErr: errBoom,
			msg:     "boom, last state: waiting for kcp",
		},
		"context is cancelled": {
			cancelled: true,
			checks:    []check{waiting},
			wantErr:   context.Canceled,
			msg:       "context canceled, last state: waiting for kcp",
		},
		"step times out": {
			timeout: time.Nanosecond,
			checks:  []check{waiting},
			wantErr: context.DeadlineExceeded,
			msg:     "timeout: context deadline exceeded, last state: waiting for kcp",
		},
		"done": {
			wait:   noWait,
			checks: []check{{done: true}},
		},
		"error is tried again": {
			wait:   noWait,
			checks: []check{{err: errBoom}, {done: true}},
			waits:  1,
		},
		"fatal error": {
			wait:    noWait,
			checks:  []check{{err: fatalError{"broken"}}},
			wantErr: fatalError{"broken"},
			msg:     "broken",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			waits := 0
			opts := Options{Timeout: tc.timeout}
			if tc.wait != nil {
				opts.Wait = func(ctx context.Context) error {
					waits++
					return tc.wait(ctx)
				}
			}
			r := New(nil, nil, nil, opts)

			calls := 0
			err := r.until(ctx, "step", func(context.Context) (bool, string, error) {
				c := tc.checks[min(calls, len(tc.checks)-1)]
				calls++
				return c.done, c.msg, c.err
			})

			assert.Equal(t, tc.waits, waits, "waits")
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.wantErr)
			assert.Equal(t, tc.msg, err.Error())
		})
	}
}
