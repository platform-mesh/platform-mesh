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
	"net/url"
	"time"

	"github.com/go-logr/logr"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// DefaultFieldOwner is the server-side apply field manager of Install and
// Init. It is the one the platform-mesh-operator has always applied these
// manifests with, so whoever applies an object next (the operator, a
// component running its init) takes over its fields and can remove them again.
const DefaultFieldOwner = "platform-mesh-operator"

// InstallOptions configure Install and InstallComponent.
type InstallOptions struct {
	// Data is what the manifest templates are rendered with. Install adds
	// the identity hashes of kcp's own APIExports (RootIdentities) unless
	// Data has them already.
	Data map[string]any
	// FieldOwner is the server-side apply field manager (default
	// DefaultFieldOwner).
	FieldOwner string
	// Retry is how long to keep trying: kcp serves an API a moment after
	// its binding is applied, so the first pass over a tree may fail on the
	// objects of that API. Zero tries once.
	Retry time.Duration
	// WorkspaceTimeout is how long a new workspace gets to become Ready
	// (default 15s).
	WorkspaceTimeout time.Duration
	// Log receives progress; the zero value discards it.
	Log logr.Logger
}

// RootExport is an APIExport of kcp in :root whose identity hash the
// manifests refer to, rendered with the template key Key.
type RootExport struct {
	Key  string
	Name string
}

// RootExports are the APIExports of kcp in :root whose identity hashes the
// manifests refer to. Everyone who renders the manifests reads the hashes by
// this list, so the template keys stay the same everywhere.
var RootExports = []RootExport{
	{Key: "apiExportRootTenancyKcpIoIdentityHash", Name: "tenancy.kcp.io"},
	{Key: "apiExportRootShardsKcpIoIdentityHash", Name: "shards.core.kcp.io"},
	{Key: "apiExportRootTopologyKcpIoIdentityHash", Name: "topology.kcp.io"},
}

// RootIdentities returns the identity hashes of RootExports, keyed as the
// manifest templates expect them. root is a client of the root workspace.
func RootIdentities(ctx context.Context, root ctrlruntimeclient.Client) (map[string]any, error) {
	out := map[string]any{}
	for _, e := range RootExports {
		export := &kcpapisv1alpha2.APIExport{}
		if err := root.Get(ctx, ctrlruntimeclient.ObjectKey{Name: e.Name}, export); err != nil {
			return nil, fmt.Errorf("getting APIExport %s: %w", e.Name, err)
		}
		out[e.Key] = export.Status.IdentityHash
	}
	return out, nil
}

// ClientFor returns the function ApplyOptions.ClientFor wants for the kcp
// that cfg reaches: a client per workspace path. Whatever path cfg.Host has
// is dropped.
func ClientFor(cfg *rest.Config) (func(wsPath string) (ctrlruntimeclient.Client, error), error) {
	u, err := url.Parse(cfg.Host)
	if err != nil {
		return nil, fmt.Errorf("parsing kcp host %q: %w", cfg.Host, err)
	}
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, kcptenancyv1alpha1.AddToScheme, kcpapisv1alpha2.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	clients := map[string]ctrlruntimeclient.Client{}
	return func(wsPath string) (ctrlruntimeclient.Client, error) {
		if cl, ok := clients[wsPath]; ok {
			return cl, nil
		}
		wsCfg := rest.CopyConfig(cfg)
		wsCfg.Host = u.Scheme + "://" + u.Host + "/clusters/" + wsPath
		cl, err := ctrlruntimeclient.New(wsCfg, ctrlruntimeclient.Options{Scheme: scheme})
		if err != nil {
			return nil, fmt.Errorf("creating a client of workspace %s: %w", wsPath, err)
		}
		clients[wsPath] = cl
		return cl, nil
	}, nil
}

// Install applies the manifest tree to the kcp that cfg reaches, starting at
// the root workspace (see ApplyTree). cfg needs to be allowed to write
// everything the tree holds, which for a whole installation means kcp admin.
func Install(ctx context.Context, cfg *rest.Config, tree fs.FS, o InstallOptions) error {
	clientFor, err := ClientFor(cfg)
	if err != nil {
		return err
	}
	apply, err := o.applyOptions(ctx, clientFor)
	if err != nil {
		return err
	}
	return o.retry(ctx, func(ctx context.Context) error {
		return ApplyTree(ctx, tree, ".", RootWorkspace, apply)
	})
}

// InstallComponent installs one component with the rights of the platform's
// installer: it applies the Base, Manifests and Init of c and adds c's WorkspaceTypes patches to the types the
// platform has already. Unlike Install with a composed tree it leaves
// everything other components added to those types in place, so components
// can install themselves one by one, in any order, once the platform tree
// (kcp.Platform) is there.
func InstallComponent(ctx context.Context, cfg *rest.Config, c Component, o InstallOptions) error {
	clientFor, err := ClientFor(cfg)
	if err != nil {
		return err
	}
	apply, err := o.applyOptions(ctx, clientFor)
	if err != nil {
		return err
	}
	tree := Union(c.Base, c.Manifests, c.Init)
	return o.retry(ctx, func(ctx context.Context) error {
		if err := ApplyTree(ctx, tree, ".", RootWorkspace, apply); err != nil {
			return err
		}
		root, err := clientFor(RootWorkspace)
		if err != nil {
			return err
		}
		for name, patch := range c.WorkspaceTypes {
			if err := patchWorkspaceType(ctx, root, name, patch); err != nil {
				return fmt.Errorf("component %s: %w", c.Name, err)
			}
		}
		return nil
	})
}

func (o InstallOptions) applyOptions(ctx context.Context, clientFor func(string) (ctrlruntimeclient.Client, error)) (ApplyOptions, error) {
	data := maps.Clone(o.Data)
	if data == nil {
		data = map[string]any{}
	}
	root, err := clientFor(RootWorkspace)
	if err != nil {
		return ApplyOptions{}, err
	}
	var ids map[string]any
	err = o.retry(ctx, func(ctx context.Context) error {
		ids, err = RootIdentities(ctx, root)
		return err
	})
	if err != nil {
		return ApplyOptions{}, err
	}
	for k, v := range ids {
		if _, ok := data[k]; !ok {
			data[k] = v
		}
	}
	owner := o.FieldOwner
	if owner == "" {
		owner = DefaultFieldOwner
	}
	return ApplyOptions{
		ClientFor:        clientFor,
		Data:             data,
		FieldOwner:       owner,
		WorkspaceTimeout: o.WorkspaceTimeout,
		Log:              o.Log,
	}, nil
}

// retry runs fn until it succeeds, for as long as o.Retry.
func (o InstallOptions) retry(ctx context.Context, fn func(context.Context) error) error {
	if o.Retry <= 0 {
		return fn(ctx)
	}
	var last error
	err := wait.PollUntilContextTimeout(ctx, time.Second, o.Retry, true, func(ctx context.Context) (bool, error) {
		last = fn(ctx)
		if last != nil {
			o.Log.V(1).Info("Bootstrap not complete yet, retrying", "error", last.Error())
		}
		return last == nil, nil
	})
	if err != nil && last != nil {
		return fmt.Errorf("%w: %w", err, last)
	}
	return err
}

// patchWorkspaceType adds patch to the WorkspaceType name of the workspace
// of cl, keeping what the type holds.
func patchWorkspaceType(ctx context.Context, cl ctrlruntimeclient.Client, name string, patch WorkspaceTypePatch) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		wst := &unstructured.Unstructured{}
		wst.SetAPIVersion(workspaceTypeAPIVersion)
		wst.SetKind(workspaceTypeKind)
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, wst); err != nil {
			return fmt.Errorf("getting WorkspaceType %s: %w", name, err)
		}
		before := wst.DeepCopy()
		if err := patch.apply(wst); err != nil {
			return err
		}
		if apiequality.Semantic.DeepEqual(before.Object, wst.Object) {
			return nil
		}
		return cl.Update(ctx, wst)
	})
}
