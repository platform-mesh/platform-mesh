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

package bootstrap

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"time"

	"github.com/go-logr/logr"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// RootWorkspace is the workspace the top of a manifest tree is applied to.
const RootWorkspace = "root"

var (
	workspaceDir     = regexp.MustCompile(`^[0-9]{2}-[a-zA-Z0-9-]+$`)
	workspaceDirName = regexp.MustCompile(`.*[0-9]{2}-([a-zA-Z0-9-]+)$`)
)

// IsWorkspaceDir says whether a directory name is "NN-<workspace>".
func IsWorkspaceDir(name string) bool {
	return workspaceDir.MatchString(name)
}

// WorkspaceName returns the workspace of a "NN-<workspace>" directory.
func WorkspaceName(dir string) (string, error) {
	m := workspaceDirName.FindStringSubmatch(dir)
	if m == nil {
		return "", fmt.Errorf("invalid workspace name: %s", dir)
	}
	return m[1], nil
}

// WorkspaceDirs returns the "NN-<workspace>" subdirectories of dir, in
// lexical order.
func WorkspaceDirs(fsys fs.FS, dir string) []string {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && IsWorkspaceDir(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// Files returns the names of the regular files directly in dir.
func Files(fsys fs.FS, dir string) ([]string, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	return files, nil
}

// ChildWorkspace returns the workspace a "NN-<name>" directory under the
// workspace parent stands for. A directory named after parent itself (such
// as "02-root" under "root") is parent again: it only orders its files after
// those of the directories before it.
func ChildWorkspace(parent, dir string) (wsPath, name string, err error) {
	name, err = WorkspaceName(dir)
	if err != nil {
		return "", "", err
	}
	if name == parent {
		return parent, name, nil
	}
	return parent + ":" + name, name, nil
}

// Visit is called by Walk for every object of a tree, with the workspace the
// object belongs to and the file it comes from.
type Visit func(wsPath, file string, obj *unstructured.Unstructured) error

// Walk renders every manifest of the tree at dir with data and calls visit
// for each object, in the order ApplyTree applies them. It touches no kcp.
func Walk(fsys fs.FS, dir, wsPath string, data map[string]any, visit Visit) error {
	files, err := Files(fsys, dir)
	if err != nil {
		return fmt.Errorf("listing %s: %w", dir, err)
	}
	for _, file := range files {
		filePath := path.Join(dir, file)
		objs, err := renderFile(fsys, filePath, data)
		if err != nil {
			return err
		}
		for _, obj := range objs {
			if err := visit(wsPath, filePath, obj); err != nil {
				return err
			}
		}
	}
	for _, sub := range WorkspaceDirs(fsys, dir) {
		child, _, err := ChildWorkspace(wsPath, sub)
		if err != nil {
			return err
		}
		if err := Walk(fsys, path.Join(dir, sub), child, data, visit); err != nil {
			return err
		}
	}
	return nil
}

func renderFile(fsys fs.FS, filePath string, data map[string]any, opts ...RenderOption) ([]*unstructured.Unstructured, error) {
	raw, err := fs.ReadFile(fsys, filePath)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filePath, err)
	}
	rendered, err := Render(raw, data, opts...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filePath, err)
	}
	objs, err := Decode(rendered)
	if err != nil {
		return nil, fmt.Errorf("%s: %w\n%s", filePath, err, rendered)
	}
	return objs, nil
}

// ApplyOptions configure ApplyTree.
type ApplyOptions struct {
	// ClientFor returns a client of the workspace at a path such as
	// "root:platform-mesh-system".
	ClientFor func(wsPath string) (ctrlruntimeclient.Client, error)
	// Data is what the manifest templates are rendered with.
	Data map[string]any
	// FieldOwner is the server-side apply field manager.
	FieldOwner string
	// Prepare, when set, sees every object before it is applied and may
	// change it. Returning false skips the object.
	Prepare func(wsPath string, obj *unstructured.Unstructured) (bool, error)
	// Tolerate, when set, sees the error of a failed apply. Returning true
	// carries on as if the object was applied.
	Tolerate func(obj *unstructured.Unstructured, err error) bool
	// WorkspaceTimeout is how long a child workspace gets to become Ready
	// (default 15s).
	WorkspaceTimeout time.Duration
	// Log receives progress; the zero value discards it.
	Log logr.Logger
}

func (o *ApplyOptions) log() logr.Logger {
	if o.Log.GetSink() == nil {
		return logr.Discard()
	}
	return o.Log
}

// ApplyTree server-side applies the manifest tree at dir of fsys to the
// workspace wsPath and the workspaces below it.
//
// The files directly in dir go to wsPath. Every "NN-<name>" subdirectory
// goes to the child workspace <name>, in NN order and once that workspace is
// Ready; a subdirectory named after wsPath itself (such as "02-root") goes
// to wsPath again. A file that fails does not stop the other files of its
// directory, but its error is returned and nothing below that directory is
// applied.
func ApplyTree(ctx context.Context, fsys fs.FS, dir, wsPath string, o ApplyOptions) error {
	log := o.log()
	cl, err := o.ClientFor(wsPath)
	if err != nil {
		return err
	}

	files, err := Files(fsys, dir)
	if err != nil {
		return fmt.Errorf("listing files in workspace: %w", err)
	}
	var applyErr error
	for _, file := range files {
		filePath := path.Join(dir, file)
		if err := ApplyFile(ctx, fsys, filePath, wsPath, cl, o); err != nil {
			log.Info("Failed to apply manifest file, continuing to next file in directory", "file", filePath, "error", err.Error())
			applyErr = err
		}
	}
	if applyErr != nil {
		return applyErr
	}

	for _, sub := range WorkspaceDirs(fsys, dir) {
		child, name, err := ChildWorkspace(wsPath, sub)
		if err != nil {
			log.Info("Failed to get workspace path, skipping", "directory", dir, "error", err.Error())
			continue
		}
		if child != wsPath {
			if err := WaitForWorkspace(ctx, wsPath, name, o); err != nil {
				return err
			}
		}
		if err := ApplyTree(ctx, fsys, path.Join(dir, sub), child, o); err != nil {
			return err
		}
	}
	return nil
}

// ApplyFile renders one manifest file and server-side applies its objects
// to the workspace of cl.
//
// Workspaces are only created: one that exists is left as it is. Nothing of
// a Workspace can be changed once it is created (kcp rejects a new type), so
// a manifest that changes, such as the type of :root:providers, applies to
// new installations only.
func ApplyFile(ctx context.Context, fsys fs.FS, filePath, wsPath string, cl ctrlruntimeclient.Client, o ApplyOptions) error {
	log := o.log()
	objs, err := renderFile(fsys, filePath, o.Data)
	if err != nil {
		return err
	}
	for _, obj := range objs {
		if o.Prepare != nil {
			ok, err := o.Prepare(wsPath, obj)
			if err != nil {
				return fmt.Errorf("%s: %w", filePath, err)
			}
			if !ok {
				log.V(1).Info("Skipping manifest", "file", filePath, "kind", obj.GetKind(), "name", obj.GetName())
				continue
			}
		}
		if exists, err := workspaceExists(ctx, cl, obj); err != nil {
			return fmt.Errorf("%s: %w", filePath, err)
		} else if exists {
			log.V(1).Info("Skipping manifest of existing Workspace", "file", filePath, "name", obj.GetName())
			continue
		}
		err := cl.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(obj),
			ctrlruntimeclient.FieldOwner(o.FieldOwner), ctrlruntimeclient.ForceOwnership)
		if err != nil {
			if o.Tolerate != nil && o.Tolerate(obj, err) {
				continue
			}
			return fmt.Errorf("applying manifest file %s (%s/%s): %w", filePath, obj.GetKind(), obj.GetName(), err)
		}
		log.Info("Applied manifest file", "file", filePath, "kind", obj.GetKind(), "name", obj.GetName())
	}
	return nil
}

// workspaceExists reports whether obj is a Workspace that exists already.
func workspaceExists(ctx context.Context, cl ctrlruntimeclient.Client, obj *unstructured.Unstructured) (bool, error) {
	gvk := obj.GroupVersionKind()
	if gvk.Group != kcptenancyv1alpha1.SchemeGroupVersion.Group || gvk.Kind != "Workspace" {
		return false, nil
	}
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(gvk)
	err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: obj.GetName()}, existing)
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err):
		return false, nil
	default:
		return false, fmt.Errorf("getting Workspace %s: %w", obj.GetName(), err)
	}
}

// WaitForWorkspace waits until the workspace name in the workspace parent
// is Ready.
func WaitForWorkspace(ctx context.Context, parent, name string, o ApplyOptions) error {
	cl, err := o.ClientFor(parent)
	if err != nil {
		return err
	}
	timeout := o.WorkspaceTimeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	log := o.log()
	err = wait.PollUntilContextTimeout(ctx, time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		ws := &kcptenancyv1alpha1.Workspace{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, ws); err != nil {
			return false, nil //nolint:nilerr // not there yet
		}
		ready := ws.Status.Phase == "Ready"
		log.Info("Waiting for workspace to be ready", "workspace", name, "ready", ready)
		return ready, nil
	})
	if err != nil {
		return fmt.Errorf("workspace %s did not become ready: %w", name, err)
	}
	return nil
}
