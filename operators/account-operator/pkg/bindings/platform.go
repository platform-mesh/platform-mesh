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

package bindings

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/kcpconfig"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// Platform is what a sync reads outside the workspace it works on: the
// rules, the APIExports they name and the WorkspaceTypes.
type Platform interface {
	// Rules returns the APIBindingRules of the platform.
	Rules(ctx context.Context) ([]pmcorev1alpha1.APIBindingRule, error)
	// Export returns the APIExport, nil if there is none.
	Export(ctx context.Context, ref pmcorev1alpha1.ExportReference) (*kcpapisv1alpha2.APIExport, error)
	// Types returns the WorkspaceType "<path>:<name>" and every type it
	// extends, transitively, in that form.
	Types(ctx context.Context, workspaceType string) ([]string, error)
}

const (
	rulesTTL  = 5 * time.Second
	exportTTL = 15 * time.Second
	typesTTL  = time.Minute
)

// KCPPlatform reads rules, APIExports and WorkspaceTypes from kcp, each in
// the workspace it lives in, and remembers them for a short time: a sync
// runs for every workspace and must not list the rules each time.
type KCPPlatform struct {
	cfg    *rest.Config
	scheme *runtime.Scheme
	// system is the path of the workspace of the rules.
	system string

	mu      sync.Mutex
	clients map[string]ctrlruntimeclient.Client
	rules   cached[[]pmcorev1alpha1.APIBindingRule]
	exports map[pmcorev1alpha1.ExportReference]cached[*kcpapisv1alpha2.APIExport]
	types   map[string]cached[[]string]

	now func() time.Time
}

type cached[T any] struct {
	value T
	at    time.Time
}

// NewKCPPlatform returns a Platform on kcp. cfg is a kcp rest config of an
// identity that can read APIExports and WorkspaceTypes wherever rules and
// workspaces refer to them; its path is ignored. system is the path of the
// workspace of the rules.
func NewKCPPlatform(cfg *rest.Config, scheme *runtime.Scheme, system string) *KCPPlatform {
	return &KCPPlatform{
		cfg:     cfg,
		scheme:  scheme,
		system:  system,
		clients: map[string]ctrlruntimeclient.Client{},
		exports: map[pmcorev1alpha1.ExportReference]cached[*kcpapisv1alpha2.APIExport]{},
		types:   map[string]cached[[]string]{},
		now:     time.Now,
	}
}

// Client returns an uncached client of the workspace at path, which may
// also be the name of its logical cluster.
func (p *KCPPlatform) Client(path string) (ctrlruntimeclient.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cl, ok := p.clients[path]; ok {
		return cl, nil
	}
	cfg, err := kcpconfig.ForWorkspace(p.cfg, path)
	if err != nil {
		return nil, err
	}
	cl, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: p.scheme})
	if err != nil {
		return nil, fmt.Errorf("creating a client of workspace %s: %w", path, err)
	}
	p.clients[path] = cl
	return cl, nil
}

// NewClient returns a new uncached client of the workspace at path, which
// may also be the name of its logical cluster. Unlike Client it is not
// kept: it is for workspaces that are looked at once.
func (p *KCPPlatform) NewClient(path string) (ctrlruntimeclient.Client, error) {
	cfg, err := kcpconfig.ForWorkspace(p.cfg, path)
	if err != nil {
		return nil, err
	}
	cl, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: p.scheme})
	if err != nil {
		return nil, fmt.Errorf("creating a client of workspace %s: %w", path, err)
	}
	return cl, nil
}

// SystemClient returns a client of the workspace of the rules.
func (p *KCPPlatform) SystemClient() (ctrlruntimeclient.Client, error) {
	return p.Client(p.system)
}

// Rules implements Platform.
func (p *KCPPlatform) Rules(ctx context.Context) ([]pmcorev1alpha1.APIBindingRule, error) {
	p.mu.Lock()
	if !p.rules.at.IsZero() && p.now().Sub(p.rules.at) < rulesTTL {
		rules := p.rules.value
		p.mu.Unlock()
		return rules, nil
	}
	p.mu.Unlock()

	cl, err := p.Client(p.system)
	if err != nil {
		return nil, err
	}
	list := &pmcorev1alpha1.APIBindingRuleList{}
	if err := cl.List(ctx, list); err != nil {
		return nil, fmt.Errorf("listing APIBindingRules in %s: %w", p.system, err)
	}

	p.mu.Lock()
	p.rules = cached[[]pmcorev1alpha1.APIBindingRule]{value: list.Items, at: p.now()}
	p.mu.Unlock()
	return list.Items, nil
}

// Export implements Platform.
func (p *KCPPlatform) Export(ctx context.Context, ref pmcorev1alpha1.ExportReference) (*kcpapisv1alpha2.APIExport, error) {
	p.mu.Lock()
	if c, ok := p.exports[ref]; ok && p.now().Sub(c.at) < exportTTL {
		p.mu.Unlock()
		return c.value, nil
	}
	p.mu.Unlock()

	cl, err := p.Client(ref.Path)
	if err != nil {
		return nil, err
	}
	export := &kcpapisv1alpha2.APIExport{}
	switch err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: ref.Name}, export); {
	case isGone(err):
		// The export, its workspace or the APIExport API of that workspace
		// is not there.
		export = nil
	case err != nil:
		return nil, fmt.Errorf("getting APIExport %s:%s: %w", ref.Path, ref.Name, err)
	}

	p.mu.Lock()
	p.exports[ref] = cached[*kcpapisv1alpha2.APIExport]{value: export, at: p.now()}
	p.mu.Unlock()
	return export, nil
}

// Types implements Platform.
func (p *KCPPlatform) Types(ctx context.Context, workspaceType string) ([]string, error) {
	p.mu.Lock()
	if c, ok := p.types[workspaceType]; ok && p.now().Sub(c.at) < typesTTL {
		p.mu.Unlock()
		return c.value, nil
	}
	p.mu.Unlock()

	var out []string
	seen := map[string]bool{}
	var visit func(string) error
	visit = func(t string) error {
		if seen[t] {
			return nil
		}
		seen[t] = true
		out = append(out, t)

		path, name, ok := splitType(t)
		if !ok {
			return nil
		}
		cl, err := p.Client(path)
		if err != nil {
			return err
		}
		wst := &kcptenancyv1alpha1.WorkspaceType{}
		switch err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, wst); {
		case isGone(err):
			// A type that is gone extends nothing.
			return nil
		case err != nil:
			return fmt.Errorf("getting WorkspaceType %s: %w", t, err)
		}
		for _, ext := range wst.Spec.Extend.With {
			extPath := ext.Path
			if extPath == "" {
				extPath = path
			}
			if err := visit(extPath + ":" + string(ext.Name)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(workspaceType); err != nil {
		return nil, err
	}

	p.mu.Lock()
	p.types[workspaceType] = cached[[]string]{value: out, at: p.now()}
	p.mu.Unlock()
	return out, nil
}

// splitType splits "<path>:<name>".
func splitType(t string) (path, name string, ok bool) {
	i := strings.LastIndex(t, ":")
	if i <= 0 || i == len(t)-1 {
		return "", "", false
	}
	return t[:i], t[i+1:], true
}

// isGone reports whether err says that the object, its workspace or its API
// is not there.
func isGone(err error) bool {
	return apierrors.IsNotFound(err) || meta.IsNoMatchError(err)
}
