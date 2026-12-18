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
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func TestSplitType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in         string
		path, name string
		ok         bool
	}{
		{in: "root:org", path: "root", name: "org", ok: true},
		{in: "root:orgs:acme:team", path: "root:orgs:acme", name: "team", ok: true},
		{in: "a:b", path: "a", name: "b", ok: true},
		{in: ""},
		{in: "org"},
		{in: ":org"},
		{in: "root:"},
		{in: ":"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			path, name, ok := splitType(tt.in)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.path, path)
			assert.Equal(t, tt.name, name)
		})
	}
}

func TestIsGone(t *testing.T) {
	t.Parallel()

	gr := schema.GroupResource{Group: "apis.kcp.io", Resource: "apiexports"}
	notFound := apierrors.NewNotFound(gr, "x")
	noKind := &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "apis.kcp.io", Kind: "APIExport"}}
	noResource := &meta.NoResourceMatchError{PartialResource: gr.WithVersion("v1alpha2")}

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "not found", err: notFound, want: true},
		{name: "wrapped not found", err: fmt.Errorf("getting: %w", notFound), want: true},
		{name: "no kind match", err: noKind, want: true},
		{name: "wrapped no kind match", err: fmt.Errorf("mapping: %w", noKind), want: true},
		{name: "no resource match", err: noResource, want: true},
		{name: "forbidden", err: apierrors.NewForbidden(gr, "x", errors.New("no")), want: false},
		{name: "unavailable", err: apierrors.NewServiceUnavailable("later"), want: false},
		{name: "other", err: errors.New("boom"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, isGone(tt.err))
		})
	}
}

// testClock is the clock of a KCPPlatform in a test.
type testClock struct{ now time.Time }

func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }

// newTestPlatform returns a KCPPlatform whose workspaces are fake clients:
// nothing is read from a server.
func newTestPlatform(t *testing.T, workspaces map[string]ctrlruntimeclient.Client) (*KCPPlatform, *testClock) {
	t.Helper()
	p := NewKCPPlatform(&rest.Config{Host: "https://kcp.invalid"}, testScheme(t), testSystem)
	clock := &testClock{now: time.Now()}
	p.now = func() time.Time { return clock.now }
	for path, cl := range workspaces {
		p.clients[path] = cl
	}
	return p, clock
}

// countingClient returns a fake client that counts its reads, and fails them
// with *fail when it is set.
func countingClient(t *testing.T, reads *int, fail *error, objs ...ctrlruntimeclient.Object) ctrlruntimeclient.Client {
	t.Helper()
	return fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
				*reads++
				if *fail != nil {
					return *fail
				}
				return c.Get(ctx, key, obj, opts...)
			},
			List: func(ctx context.Context, c ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
				*reads++
				if *fail != nil {
					return *fail
				}
				return c.List(ctx, list, opts...)
			},
		}).Build()
}

func TestKCPPlatform_Client(t *testing.T) {
	t.Parallel()

	p, _ := newTestPlatform(t, nil)
	a, err := p.SystemClient()
	require.NoError(t, err)
	b, err := p.Client(testSystem)
	require.NoError(t, err)
	assert.Same(t, a, b, "one client per workspace")

	other, err := p.Client("root:other")
	require.NoError(t, err)
	assert.NotSame(t, a, other)

	// NewClient is not kept, and does not return a kept one.
	fresh, err := p.NewClient(testSystem)
	require.NoError(t, err)
	assert.NotSame(t, a, fresh)
	again, err := p.Client(testSystem)
	require.NoError(t, err)
	assert.Same(t, a, again)
	assert.Len(t, p.clients, 2)

	bad := NewKCPPlatform(&rest.Config{Host: "https://kcp.invalid:not-a-port"}, testScheme(t), testSystem)
	_, err = bad.SystemClient()
	require.Error(t, err)
	_, err = bad.NewClient(testSystem)
	require.Error(t, err)
	_, err = bad.Rules(t.Context())
	require.Error(t, err)
	_, err = bad.Export(t.Context(), exportA)
	require.Error(t, err)
	_, err = bad.Types(t.Context(), "root:org")
	require.Error(t, err)
}

func TestKCPPlatform_Rules(t *testing.T) {
	t.Parallel()

	var reads int
	var fail error
	r1 := rule("r1", refs(exportA))
	cl := countingClient(t, &reads, &fail, &r1)
	p, clock := newTestPlatform(t, map[string]ctrlruntimeclient.Client{testSystem: cl})

	names := func(rules []pmcorev1alpha1.APIBindingRule) []string {
		out := make([]string, 0, len(rules))
		for _, r := range rules {
			out = append(out, r.Name)
		}
		return out
	}

	rules, err := p.Rules(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"r1"}, names(rules))
	assert.Equal(t, 1, reads)

	// Remembered for a while.
	r2 := rule("r2", refs(exportB))
	require.NoError(t, cl.Create(t.Context(), &r2))
	clock.advance(rulesTTL - time.Millisecond)
	rules, err = p.Rules(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"r1"}, names(rules))
	assert.Equal(t, 1, reads)

	clock.advance(time.Millisecond)
	rules, err = p.Rules(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"r1", "r2"}, names(rules))
	assert.Equal(t, 2, reads)

	// An error is not remembered.
	clock.advance(rulesTTL)
	fail = errors.New("boom")
	_, err = p.Rules(t.Context())
	require.ErrorContains(t, err, "listing APIBindingRules in root:platform-mesh-system: boom")
	fail = nil
	rules, err = p.Rules(t.Context())
	require.NoError(t, err)
	assert.Len(t, rules, 2)
}

func TestKCPPlatform_Export(t *testing.T) {
	t.Parallel()

	var reads int
	var fail error
	cl := countingClient(t, &reads, &fail, &kcpapisv1alpha2.APIExport{ObjectMeta: metav1.ObjectMeta{Name: exportA.Name}})
	p, clock := newTestPlatform(t, map[string]ctrlruntimeclient.Client{exportA.Path: cl})
	missing := pmcorev1alpha1.ExportReference{Name: "missing.example.io", Path: exportA.Path}

	export, err := p.Export(t.Context(), exportA)
	require.NoError(t, err)
	require.NotNil(t, export)
	assert.Equal(t, exportA.Name, export.Name)

	export, err = p.Export(t.Context(), missing)
	require.NoError(t, err)
	assert.Nil(t, export, "an export that is not there is no error")
	assert.Equal(t, 2, reads)

	// Both are remembered for a while, the missing one too.
	clock.advance(exportTTL - time.Millisecond)
	_, err = p.Export(t.Context(), exportA)
	require.NoError(t, err)
	export, err = p.Export(t.Context(), missing)
	require.NoError(t, err)
	assert.Nil(t, export)
	assert.Equal(t, 2, reads)

	clock.advance(time.Millisecond)
	require.NoError(t, cl.Create(t.Context(), &kcpapisv1alpha2.APIExport{ObjectMeta: metav1.ObjectMeta{Name: missing.Name}}))
	export, err = p.Export(t.Context(), missing)
	require.NoError(t, err)
	assert.NotNil(t, export)
	assert.Equal(t, 3, reads)

	// A workspace without the APIExport API has no export either.
	clock.advance(exportTTL)
	fail = &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "apis.kcp.io", Kind: "APIExport"}}
	export, err = p.Export(t.Context(), exportA)
	require.NoError(t, err)
	assert.Nil(t, export)

	// Another error is returned, and not remembered.
	clock.advance(exportTTL)
	fail = errors.New("boom")
	_, err = p.Export(t.Context(), exportA)
	require.ErrorContains(t, err, "getting APIExport root:providers:a:a.example.io: boom")
	fail = nil
	export, err = p.Export(t.Context(), exportA)
	require.NoError(t, err)
	assert.NotNil(t, export)
}

func workspaceType(name string, extends ...kcptenancyv1alpha1.WorkspaceTypeReference) *kcptenancyv1alpha1.WorkspaceType {
	return &kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       kcptenancyv1alpha1.WorkspaceTypeSpec{Extend: kcptenancyv1alpha1.WorkspaceTypeExtension{With: extends}},
	}
}

func TestKCPPlatform_Types(t *testing.T) {
	t.Parallel()

	var reads int
	var fail error
	root := countingClient(t, &reads, &fail,
		// The path of a type in the same workspace may be left out.
		workspaceType("org", kcptenancyv1alpha1.WorkspaceTypeReference{Name: "account"}, kcptenancyv1alpha1.WorkspaceTypeReference{Name: "extra", Path: "root:types"}),
		workspaceType("account", kcptenancyv1alpha1.WorkspaceTypeReference{Name: "bindings", Path: "root"}),
		// A cycle.
		workspaceType("bindings", kcptenancyv1alpha1.WorkspaceTypeReference{Name: "org", Path: "root"}),
		workspaceType("plain"),
	)
	types := countingClient(t, &reads, &fail,
		workspaceType("extra", kcptenancyv1alpha1.WorkspaceTypeReference{Name: "base"}, kcptenancyv1alpha1.WorkspaceTypeReference{Name: "gone"}),
		workspaceType("base"),
	)
	p, clock := newTestPlatform(t, map[string]ctrlruntimeclient.Client{"root": root, "root:types": types})

	got, err := p.Types(t.Context(), "root:org")
	require.NoError(t, err)
	assert.Equal(t, []string{"root:org", "root:account", "root:bindings", "root:types:extra", "root:types:base", "root:types:gone"}, got)
	assert.Equal(t, 6, reads)

	got, err = p.Types(t.Context(), "root:plain")
	require.NoError(t, err)
	assert.Equal(t, []string{"root:plain"}, got)

	got, err = p.Types(t.Context(), "root:unknown")
	require.NoError(t, err)
	assert.Equal(t, []string{"root:unknown"}, got, "a type that is gone extends nothing")

	got, err = p.Types(t.Context(), "no-path")
	require.NoError(t, err)
	assert.Equal(t, []string{"no-path"}, got)

	// Remembered for a while.
	reads = 0
	clock.advance(typesTTL - time.Second)
	_, err = p.Types(t.Context(), "root:org")
	require.NoError(t, err)
	assert.Zero(t, reads)

	// An error is returned, and not remembered.
	clock.advance(typesTTL)
	fail = errors.New("boom")
	_, err = p.Types(t.Context(), "root:org")
	require.ErrorContains(t, err, "getting WorkspaceType root:org: boom")
	fail = nil
	got, err = p.Types(t.Context(), "root:org")
	require.NoError(t, err)
	assert.Len(t, got, 6)
}
