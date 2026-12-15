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

package schemahandler_test

import (
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"

	"go.platform-mesh.io/kubernetes-graphql-gateway/listener/pkg/schemahandler"
)

var testJSON = []byte("{\"key\":\"value\"}")

func TestNewIOHandler(t *testing.T) {
	tempDir := t.TempDir()

	tests := map[string]struct {
		schemasDir string
		expectErr  bool
	}{
		"valid_directory":        {schemasDir: tempDir, expectErr: false},
		"non_existent_directory": {schemasDir: path.Join(tempDir, "non-existent"), expectErr: false},
		"invalid_directory":      {schemasDir: "/dev/null/schemas", expectErr: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := schemahandler.NewFileHandler(tc.schemasDir)
			if tc.expectErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestRead(t *testing.T) {
	tempDir := t.TempDir()

	validClusterName := "root:orgs:default"

	validFile := filepath.Join(tempDir, validClusterName)

	err := os.WriteFile(validFile, testJSON, 0644)
	assert.NoError(t, err)

	handler, err := schemahandler.NewFileHandler(tempDir)
	assert.NoError(t, err)

	tests := map[string]struct {
		clusterName string
		expectErr   bool
	}{
		"valid_file":        {clusterName: validClusterName, expectErr: false},
		"non_existent_file": {clusterName: "root:non-existent", expectErr: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := handler.Read(t.Context(), tc.clusterName)
			if tc.expectErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestWrite(t *testing.T) {
	tempDir := t.TempDir()
	handler, err := schemahandler.NewFileHandler(tempDir)
	assert.NoError(t, err)

	tests := map[string]struct {
		clusterName string
		expectErr   bool
	}{
		"valid_write":         {clusterName: "root:orgs:default", expectErr: false},
		"subdirectory_path":   {clusterName: "virtual-workspace/api-export-ws", expectErr: false},
		"nested_subdirectory": {clusterName: "some/nested/path/workspace", expectErr: false},
		"invalid_file_chars":  {clusterName: "invalid\x00name", expectErr: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if err := handler.Write(t.Context(), testJSON, tc.clusterName); tc.expectErr {
				assert.Error(t, err)
				return
			}

			writtenData, err := os.ReadFile(filepath.Join(tempDir, tc.clusterName))
			assert.NoError(t, err)
			assert.Equal(t, string(writtenData), string(testJSON))
		})
	}
}

func TestDelete(t *testing.T) {
	tempDir := t.TempDir()
	handler, err := schemahandler.NewFileHandler(tempDir)
	assert.NoError(t, err)

	existing := "root:orgs:default"
	nested := filepath.Join("some", "nested", "path", "workspace")

	err = os.WriteFile(filepath.Join(tempDir, existing), testJSON, 0o644)
	assert.NoError(t, err)
	err = os.MkdirAll(filepath.Join(tempDir, filepath.Dir(nested)), 0o755)
	assert.NoError(t, err)
	err = os.WriteFile(filepath.Join(tempDir, nested), testJSON, 0o644)
	assert.NoError(t, err)

	tests := map[string]struct {
		clusterName   string
		expectErr     bool
		expectMissing bool
	}{
		"existing_file":     {clusterName: existing},
		"nested_file":       {clusterName: nested},
		"non_existent_file": {clusterName: "does/not/exist", expectErr: true, expectMissing: true},
		"invalid_path":      {clusterName: "invalid\x00name", expectErr: true},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			err := handler.Delete(t.Context(), tc.clusterName)
			if tc.expectErr {
				assert.Error(t, err)
				if tc.expectMissing {
					assert.ErrorIs(t, err, schemahandler.ErrNotExist)
				} else {
					assert.NotErrorIs(t, err, schemahandler.ErrNotExist)
				}
				return
			}
			assert.NoError(t, err)
			_, statErr := os.Stat(filepath.Join(tempDir, tc.clusterName))
			assert.Error(t, statErr)
		})
	}
}

func TestWriteRestrictsPermissions(t *testing.T) {
	tempDir := t.TempDir()
	handler, err := schemahandler.NewFileHandler(tempDir)
	assert.NoError(t, err)

	// A directory and a file left behind by an earlier version with
	// world-accessible modes.
	assert.NoError(t, os.MkdirAll(filepath.Join(tempDir, "root:org"), 0o777))
	assert.NoError(t, os.Chmod(filepath.Join(tempDir, "root:org"), 0o777))
	legacy := filepath.Join(tempDir, "legacy")
	assert.NoError(t, os.WriteFile(legacy, testJSON, 0o777))
	assert.NoError(t, os.Chmod(legacy, 0o777))

	assert.NoError(t, handler.Write(t.Context(), testJSON, "root:org/nested"))
	assert.NoError(t, handler.Write(t.Context(), testJSON, "legacy"))

	for _, p := range []string{filepath.Join(tempDir, "root:org/nested"), legacy} {
		info, err := os.Stat(p)
		assert.NoError(t, err)
		assert.Zero(t, info.Mode().Perm()&0o007, "%s must not be accessible by others, got %v", p, info.Mode().Perm())
		assert.Zero(t, info.Mode().Perm()&0o022, "%s must not be writable by group/others, got %v", p, info.Mode().Perm())
	}

	for _, d := range []string{tempDir, filepath.Join(tempDir, "root:org")} {
		info, err := os.Stat(d)
		assert.NoError(t, err)
		assert.Zero(t, info.Mode().Perm()&0o007, "%s must not be accessible by others, got %v", d, info.Mode().Perm())
	}
}

func TestNewFileHandlerTightensExistingDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "schemas")
	assert.NoError(t, os.MkdirAll(dir, 0o777))
	assert.NoError(t, os.Chmod(dir, 0o777))

	_, err := schemahandler.NewFileHandler(dir)
	assert.NoError(t, err)

	info, err := os.Stat(dir)
	assert.NoError(t, err)
	assert.Zero(t, info.Mode().Perm()&0o007, "schemas dir must not be accessible by others, got %v", info.Mode().Perm())
}

func TestWriteDoesNotTouchDirsOutsideSchemasDir(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	assert.NoError(t, os.MkdirAll(outside, 0o755))
	assert.NoError(t, os.Chmod(outside, 0o755))

	handler, err := schemahandler.NewFileHandler(filepath.Join(root, "schemas"))
	assert.NoError(t, err)
	_ = handler.Write(t.Context(), testJSON, "../outside/x")

	info, err := os.Stat(outside)
	assert.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm(), "directories outside the schemas dir must keep their mode")
}
