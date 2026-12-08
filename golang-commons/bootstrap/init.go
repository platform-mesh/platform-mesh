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
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

// A component has one identity in kcp, its operator identity: a
// ServiceAccount that is admin of the component's workspace and of nothing
// else. The installer of the platform, the one holder of kcp admin, creates
// the workspace and that identity (GrantOperator) and hands the component
// its kubeconfig. With it the component first installs its own objects
// (Init, its "init" command, run as an init container) and then runs.
//
// Today every component's workspace is SystemWorkspace, which they share;
// that is why the ServiceAccounts are named after the components.

const (
	// OperatorNamespace is the namespace of the operator ServiceAccounts.
	OperatorNamespace = "default"
	// workspaceAdminRole is the ClusterRole that makes a subject admin of a
	// workspace, workspaceAccessRole the one that lets it in at all.
	workspaceAdminRole  = "cluster-admin"
	workspaceAccessRole = "system:kcp:workspace:access"
)

// OperatorServiceAccount returns the name of the ServiceAccount a component
// installs its objects and runs as: "<component>-operator".
func OperatorServiceAccount(component string) string {
	return component + "-operator"
}

// HasInit says whether c has objects it installs itself.
func (c Component) HasInit() bool {
	return c.Init != nil && len(WorkspaceDirs(c.Init, ".")) > 0
}

// initDirs returns the directories of c.Init in apply order. Every one has
// to be a directory of SystemWorkspace: a component writes nowhere else.
func (c Component) initDirs() ([]string, error) {
	if c.Init == nil {
		return nil, nil
	}
	entries, err := fs.ReadDir(c.Init, ".")
	if err != nil {
		return nil, fmt.Errorf("component %s: %w", c.Name, err)
	}
	dirs := make([]string, 0, len(entries))
	for _, e := range entries {
		ws, _, err := ChildWorkspace(RootWorkspace, e.Name())
		if !e.IsDir() || !IsWorkspaceDir(e.Name()) || err != nil || ws != SystemWorkspace {
			return nil, fmt.Errorf("component %s: init/%s is not a directory of %s", c.Name, e.Name(), SystemWorkspace)
		}
		dirs = append(dirs, e.Name())
	}
	return dirs, nil
}

// GrantOperator gives a component its operator identity: the ServiceAccount
// OperatorServiceAccount(component) in the workspace of ws, admin of that
// workspace. ws is a client of the component's workspace that may write RBAC
// there, which makes this the job of the platform's installer. It returns
// the name of the ServiceAccount.
func GrantOperator(ctx context.Context, ws ctrlruntimeclient.Client, component string) (string, error) {
	name := OperatorServiceAccount(component)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: OperatorNamespace}}
	if err := ws.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("creating namespace %s: %w", OperatorNamespace, err)
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: OperatorNamespace, Name: name}}
	if err := ws.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("creating ServiceAccount %s: %w", name, err)
	}
	subjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: OperatorNamespace, Name: name}}
	for binding, role := range map[string]string{name: workspaceAdminRole, name + "-access": workspaceAccessRole} {
		crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: binding}}
		if _, err := controllerutil.CreateOrUpdate(ctx, ws, crb, func() error {
			crb.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role}
			crb.Subjects = subjects
			return nil
		}); err != nil {
			return "", fmt.Errorf("ClusterRoleBinding %s: %w", binding, err)
		}
	}
	return name, nil
}

// OperatorConfig returns the rest config of a component: kcp as cfg reaches
// it, authenticated with the operator token alone.
func OperatorConfig(cfg *rest.Config, token string) *rest.Config {
	operator := rest.AnonymousClientConfig(cfg)
	operator.BearerToken = token
	return operator
}

// Init is a component installing itself: it applies c.Init to
// SystemWorkspace, as the identity of cfg, the component's operator
// identity. Whatever path cfg.Host has is dropped.
//
// The identity hashes of kcp's own APIExports, which permission claims
// refer to, are read from the APIBindings of SystemWorkspace unless o.Data
// has them. Init does not apply anything until every hash its manifests
// refer to is there.
func Init(ctx context.Context, cfg *rest.Config, c Component, o InstallOptions) error {
	clientFor, err := ClientFor(cfg)
	if err != nil {
		return err
	}
	system, err := clientFor(SystemWorkspace)
	if err != nil {
		return err
	}
	dirs, err := c.initDirs()
	if err != nil {
		return err
	}
	needed, err := referencedRootIdentities(c.Init)
	if err != nil {
		return fmt.Errorf("component %s: %w", c.Name, err)
	}
	owner := o.FieldOwner
	if owner == "" {
		owner = DefaultFieldOwner
	}
	return o.retry(ctx, func(ctx context.Context) error {
		data := maps.Clone(o.Data)
		if data == nil {
			data = map[string]any{}
		}
		ids, err := boundIdentities(ctx, system)
		if err != nil {
			return err
		}
		for k, v := range ids {
			if _, ok := data[k]; !ok {
				data[k] = v
			}
		}
		// A missing hash would render as "<no value>" and leave the
		// permission claims broken: wait until SystemWorkspace has it bound.
		for _, e := range needed {
			if v, ok := data[e.Key].(string); !ok || v == "" {
				return fmt.Errorf("identity hash of APIExport %s is not bound in %s yet", e.Name, SystemWorkspace)
			}
		}
		apply := ApplyOptions{ClientFor: clientFor, Data: data, FieldOwner: owner, Log: o.Log}
		for _, dir := range dirs {
			if err := ApplyTree(ctx, c.Init, dir, SystemWorkspace, apply); err != nil {
				return fmt.Errorf("component %s: %w", c.Name, err)
			}
		}
		return nil
	})
}

// boundIdentities returns the identity hashes of kcp's own APIExports as
// the workspace of cl has them bound, keyed like RootIdentities.
func boundIdentities(ctx context.Context, cl ctrlruntimeclient.Client) (map[string]any, error) {
	bindings := &kcpapisv1alpha2.APIBindingList{}
	if err := cl.List(ctx, bindings); err != nil {
		return nil, fmt.Errorf("listing APIBindings: %w", err)
	}
	out := map[string]any{}
	for _, binding := range bindings.Items {
		if binding.Spec.Reference.Export == nil {
			continue
		}
		for _, e := range RootExports {
			if binding.Spec.Reference.Export.Name != e.Name || binding.Spec.Reference.Export.Path != RootWorkspace {
				continue
			}
			for _, r := range binding.Status.BoundResources {
				if r.Schema.IdentityHash != "" {
					out[e.Key] = r.Schema.IdentityHash
				}
			}
		}
	}
	return out, nil
}

// referencedRootIdentities returns the RootExports whose template key a file
// of fsys refers to, in the order of RootExports.
func referencedRootIdentities(fsys fs.FS) ([]RootExport, error) {
	if fsys == nil {
		return nil, nil
	}
	found := map[string]bool{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		for _, e := range RootExports {
			if strings.Contains(string(raw), "."+e.Key) {
				found[e.Key] = true
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []RootExport
	for _, e := range RootExports {
		if found[e.Key] {
			out = append(out, e)
		}
	}
	return out, nil
}
