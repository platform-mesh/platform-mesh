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

package schemahandler

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	ErrCreateSchemasDir = errors.New("failed to create or access schemas directory")
	ErrWriteJSONFile    = errors.New("failed to write JSON to file")
)

// Schema files embed cluster connection metadata, which can include bearer
// tokens, kubeconfigs and client private keys, so neither the files nor their
// directories may be accessible by others. The chart runs gateway and
// listener from the same image and security context (same UID); group read
// access is kept for setups that share the volume through a common fsGroup.
const (
	schemaDirMode  os.FileMode = 0o750
	schemaFileMode os.FileMode = 0o640
)

// FileHandler is a simple, concrete file store for schemas.
// It provides basic Read/Write/Delete operations backed by the local filesystem.
type FileHandler struct {
	// schemasDir is the base directory where schema files are stored.
	schemasDir string
}

// NewFileHandler constructs a concrete FileHandler that stores files under schemasDir.
func NewFileHandler(schemasDir string) (*FileHandler, error) {
	if err := os.MkdirAll(schemasDir, schemaDirMode); err != nil {
		return nil, errors.Join(ErrCreateSchemasDir, err)
	}
	tightenDirs(schemasDir, schemasDir)
	return &FileHandler{schemasDir: schemasDir}, nil
}

// tightenDirs restricts the permissions of dir and every directory between it
// and base (inclusive). MkdirAll only applies the mode to directories it
// creates, so this also fixes directories created by earlier versions with
// world-accessible permissions. It is best effort: base may be a volume mount
// point owned by another user, which must not prevent the listener from
// working.
func tightenDirs(base, dir string) {
	base = filepath.Clean(base)
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if d != base && !strings.HasPrefix(d, base+string(filepath.Separator)) {
			return // never touch anything outside base
		}
		_ = os.Chmod(d, schemaDirMode)
		if d == base {
			return
		}
	}
}

// Read reads the schema file for the given cluster name (relative path) from the schemasDir.
func (h *FileHandler) Read(_ context.Context, clusterName string) ([]byte, error) {
	fileName := path.Join(h.schemasDir, clusterName)
	JSON, err := os.ReadFile(fileName)
	if err != nil {
		return nil, errors.Join(ErrNotExist, err)
	}
	return JSON, nil
}

// Write writes the given JSON bytes under the clusterName path, creating subdirectories as needed.
func (h *FileHandler) Write(_ context.Context, JSON []byte, clusterName string) error {
	fileName := path.Join(h.schemasDir, clusterName)
	// Create intermediate directories if they don't exist
	dir := filepath.Dir(fileName)
	if err := os.MkdirAll(dir, schemaDirMode); err != nil {
		return errors.Join(ErrWriteJSONFile, err)
	}
	tightenDirs(h.schemasDir, dir)
	if err := os.WriteFile(fileName, JSON, schemaFileMode); err != nil {
		return errors.Join(ErrWriteJSONFile, err)
	}
	// WriteFile only applies the mode when creating the file; tighten files
	// written by earlier versions with world-accessible permissions.
	if err := os.Chmod(fileName, schemaFileMode); err != nil {
		return errors.Join(ErrWriteJSONFile, err)
	}
	return nil
}

// Delete removes the schema file for the given cluster name.
func (h *FileHandler) Delete(_ context.Context, clusterName string) error {
	fileName := path.Join(h.schemasDir, clusterName)
	if err := os.Remove(fileName); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.Join(ErrNotExist, err)
		}
		return fmt.Errorf("failed to delete schema %q: %w", clusterName, err)
	}
	return nil
}
