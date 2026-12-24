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

package migrate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const authorizationStateFile = "authorization-state.json"

type authorizationState struct {
	Version      int
	Installation types.UID
	Namespace    string
	Backend      string
	Prepared     bool
	Workspaces   map[string]workspaceState
}
type workspaceState struct {
	AccountUID           types.UID
	Origin, Name, Store  string
	Accounts, Namespaces assignmentDigest
}
type assignmentDigest struct {
	Count  int
	SHA256 string
}

// Sort and deduplicate logical assignments so API ordering and overlapping
// bindings do not affect verification. No usernames go into the backup.
func digest(keys []string) assignmentDigest {
	slices.Sort(keys)
	keys = slices.Compact(keys)
	sum := sha256.New()
	for _, key := range keys {
		_, _ = fmt.Fprintln(sum, key)
	}
	return assignmentDigest{len(keys), fmt.Sprintf("%x", sum.Sum(nil))}
}

type roleKeys struct{ accounts, namespaces []string }

func (r *roleKeys) add(ns, role, kind, user string) {
	key := strconv.Quote(role) + ":" + strconv.Quote(kind) + ":" + strconv.Quote(user)
	if ns == "" {
		r.accounts = append(r.accounts, key)
	} else {
		r.namespaces = append(r.namespaces, strconv.Quote(ns)+":"+key)
	}
}

func bindingKeys(ctx context.Context, c ctrlruntimeclient.Client) (roleKeys, error) {
	var keys roleKeys
	filter := ctrlruntimeclient.MatchingLabels{pmauthorization.ManagedLabel: "true"}
	var accounts rbacv1.ClusterRoleBindingList
	if err := c.List(ctx, &accounts, filter); err != nil {
		return keys, err
	}
	for _, b := range accounts.Items {
		if role, ok := pmauthorization.RoleOf(&b); ok && b.DeletionTimestamp.IsZero() {
			for _, s := range b.Subjects {
				keys.add("", role, s.Kind, s.Name)
			}
		}
	}
	var namespaces rbacv1.RoleBindingList
	if err := c.List(ctx, &namespaces, filter); err != nil {
		return keys, err
	}
	for _, b := range namespaces.Items {
		if role, ok := pmauthorization.NamespaceRoleOf(&b); ok && b.DeletionTimestamp.IsZero() {
			for _, s := range b.Subjects {
				keys.add(b.Namespace, role, s.Kind, s.Name)
			}
		}
	}
	return keys, nil
}

func (i *authorizationInventory) snapshot(ctx context.Context, instance *unstructured.Unstructured, backend string) (authorizationState, error) {
	state := authorizationState{Version: 1, Installation: instance.GetUID(), Namespace: instance.GetNamespace(), Backend: backend, Workspaces: map[string]workspaceState{}}
	for _, a := range i.accounts {
		cluster := a.info.GeneratedClusterId
		keys, err := bindingKeys(ctx, a.child)
		if err != nil {
			return state, fmt.Errorf("reading assignments in %s: %w", cluster, err)
		}
		w := workspaceState{a.account.UID, a.info.OriginClusterId, a.info.Name, a.storeID, digest(keys.accounts), digest(keys.namespaces)}
		if i.expected != nil {
			want, ok := i.expected[cluster]
			if !ok || digest(want.accounts) != w.Accounts || digest(want.namespaces) != w.Namespaces {
				return state, fmt.Errorf("workspace %s: bindings differ from OpenFGA assignments", cluster)
			}
		}
		if _, exists := state.Workspaces[cluster]; exists {
			return state, fmt.Errorf("duplicate workspace %s", cluster)
		}
		state.Workspaces[cluster] = w
	}
	return state, nil
}

func (e *Env) verifyState(actual authorizationState) error {
	file := filepath.Join(e.BackupDir, authorizationStateFile)
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("restore the original --backup-dir: %w", err)
	}
	var saved authorizationState
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("restore %s from backup: %w", file, err)
	}
	if !saved.Prepared || saved.Version != actual.Version || saved.Installation != actual.Installation || saved.Namespace != actual.Namespace || saved.Backend != actual.Backend || saved.Workspaces == nil {
		return fmt.Errorf("incomplete or mismatched %s; restore the prepared backup for this installation", file)
	}
	for cluster, w := range saved.Workspaces {
		if got, ok := actual.Workspaces[cluster]; !ok || got != w {
			return fmt.Errorf("workspace %s missing or changed; compare its identity and assignments with %s before retrying", cluster, file)
		}
	}
	for cluster := range actual.Workspaces {
		if _, ok := saved.Workspaces[cluster]; !ok {
			return fmt.Errorf("unexpected workspace %s; check %s before retrying", cluster, file)
		}
	}
	return nil
}

func (e *Env) saveState(state authorizationState) error {
	file := filepath.Join(e.BackupDir, authorizationStateFile)
	state.Prepared = true
	tmp, err := os.CreateTemp(e.BackupDir, ".authorization-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := writeJSON(tmp.Name(), state); err != nil {
		return err
	}
	// Publish only a complete file and never replace evidence from an earlier run.
	if err := os.Link(tmp.Name(), file); errors.Is(err, os.ErrExist) {
		return e.verifyState(state)
	} else if err != nil {
		return err
	}
	e.notef("Saved evidence for %d workspaces in %s", len(state.Workspaces), file)
	return nil
}
