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
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/backup-operator/pkg/storage"
)

func TestMoveAll(t *testing.T) {
	const (
		id    = "20260102-030405"
		full  = "Full-00000000-00000200-9999999999"
		chunk = "Incr-00000201-00000250-9999999999/0000000001"
	)
	unrelated := []string{
		"backups-other/v2/" + full,
		"before-restore-20000101-000000/backups/v2/" + full,
		"before-restore-20000101-000000/" + full,
		"pm/platform-mesh-system/daily.tar",
		"v2-notes.txt",
	}
	tests := map[string]struct {
		prefix string
		from   string
		to     string
	}{
		"normal prefix": {
			prefix: "backups",
			from:   "backups/v2/",
			to:     "before-restore-" + id + "/backups/v2/",
		},
		"trailing slash prefix": {
			prefix: "backups/",
			from:   "backups/v2/",
			to:     "before-restore-" + id + "/backups/v2/",
		},
		// druid reads the whole bucket of an empty prefix, a moved object with v2/ in its
		// key would still be restored from.
		"empty prefix": {
			prefix: "",
			from:   "v2/",
			to:     "before-restore-" + id + "/",
		},
		"root prefix": {
			prefix: "/",
			from:   "/v2/",
			to:     "before-restore-" + id + "/",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := storage.NewMemory()
			for _, key := range unrelated {
				require.NoError(t, storage.PutBytes(ctx, s, key, []byte(key)))
			}
			for _, snap := range []string{full, chunk} {
				require.NoError(t, storage.PutBytes(ctx, s, tc.from+snap, []byte(snap)))
			}

			require.NoError(t, moveAll(ctx, s, tc.prefix, BeforePrefix(tc.prefix, id)))

			assert.ElementsMatch(t, append(slices.Clone(unrelated), tc.to+full, tc.to+chunk), s.Keys())
			for _, snap := range []string{full, chunk} {
				data, err := storage.GetBytes(ctx, s, tc.to+snap)
				if assert.NoError(t, err) {
					assert.Equal(t, snap, string(data))
				}
			}
		})
	}
}
