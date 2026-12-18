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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

const (
	testSystem    = "root:platform-mesh-system"
	testWorkspace = "root:orgs:acme"
	testFinalizer = "test.platform-mesh.io/hold"
)

var (
	bootstrapRef = pmcorev1alpha1.ExportReference{Name: pmcorev1alpha1.BindingsExportName, Path: testSystem}
	exportA      = pmcorev1alpha1.ExportReference{Name: "a.example.io", Path: "root:providers:a"}
	exportB      = pmcorev1alpha1.ExportReference{Name: "b.example.io", Path: "root:providers:b"}
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, AddToScheme(s))
	return s
}

func testWS() Workspace {
	return Workspace{Path: testWorkspace, Type: "root:org", Types: []string{"root:org"}, Labels: map[string]string{}}
}

// fakePlatform is a Platform held in memory.
type fakePlatform struct {
	rules      []pmcorev1alpha1.APIBindingRule
	rulesErr   error
	exports    map[pmcorev1alpha1.ExportReference]*kcpapisv1alpha2.APIExport
	exportErrs map[pmcorev1alpha1.ExportReference]error
	types      map[string][]string
	typesErr   error
}

// newPlatform returns a platform with the bootstrap export, which claims
// apibindings, and the given rules.
func newPlatform(rules ...pmcorev1alpha1.APIBindingRule) *fakePlatform {
	p := &fakePlatform{
		rules:      rules,
		exports:    map[pmcorev1alpha1.ExportReference]*kcpapisv1alpha2.APIExport{},
		exportErrs: map[pmcorev1alpha1.ExportReference]error{},
		types:      map[string][]string{},
	}
	p.addExport(bootstrapRef, exportClaim("apis.kcp.io", "apibindings", "", "get", "list", "watch"))
	return p
}

func (p *fakePlatform) addExport(ref pmcorev1alpha1.ExportReference, claims ...kcpapisv1alpha2.PermissionClaim) *fakePlatform {
	p.exports[ref] = &kcpapisv1alpha2.APIExport{
		ObjectMeta: metav1.ObjectMeta{Name: ref.Name},
		Spec:       kcpapisv1alpha2.APIExportSpec{PermissionClaims: claims},
	}
	return p
}

func (p *fakePlatform) Rules(context.Context) ([]pmcorev1alpha1.APIBindingRule, error) {
	return p.rules, p.rulesErr
}

func (p *fakePlatform) Export(_ context.Context, ref pmcorev1alpha1.ExportReference) (*kcpapisv1alpha2.APIExport, error) {
	if err := p.exportErrs[ref]; err != nil {
		return nil, err
	}
	return p.exports[ref], nil
}

func (p *fakePlatform) Types(_ context.Context, workspaceType string) ([]string, error) {
	if p.typesErr != nil {
		return nil, p.typesErr
	}
	if ts, ok := p.types[workspaceType]; ok {
		return ts, nil
	}
	return []string{workspaceType}, nil
}

func exportClaim(group, resource, identityHash string, verbs ...string) kcpapisv1alpha2.PermissionClaim {
	return kcpapisv1alpha2.PermissionClaim{
		GroupResource: kcpapisv1alpha2.GroupResource{Group: group, Resource: resource},
		Verbs:         verbs,
		IdentityHash:  identityHash,
	}
}

func bindingClaim(state kcpapisv1alpha2.AcceptablePermissionClaimState, group, resource, identityHash string, verbs ...string) kcpapisv1alpha2.AcceptablePermissionClaim {
	return kcpapisv1alpha2.AcceptablePermissionClaim{
		ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{
			PermissionClaim: exportClaim(group, resource, identityHash, verbs...),
			Selector:        kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true},
		},
		State: state,
	}
}

func accepted(group, resource, identityHash string, verbs ...string) kcpapisv1alpha2.AcceptablePermissionClaim {
	return bindingClaim(kcpapisv1alpha2.ClaimAccepted, group, resource, identityHash, verbs...)
}

func rejected(group, resource, identityHash string, verbs ...string) kcpapisv1alpha2.AcceptablePermissionClaim {
	return bindingClaim(kcpapisv1alpha2.ClaimRejected, group, resource, identityHash, verbs...)
}

func withLabelSelector(c kcpapisv1alpha2.AcceptablePermissionClaim, matchLabels map[string]string) kcpapisv1alpha2.AcceptablePermissionClaim {
	c.Selector = kcpapisv1alpha2.PermissionClaimSelector{LabelSelector: metav1.LabelSelector{MatchLabels: matchLabels}}
	return c
}

type bindingOpt func(*kcpapisv1alpha2.APIBinding)

func bound() bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) { b.Status.Phase = kcpapisv1alpha2.APIBindingPhaseBound }
}

func managed() bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) {
		b.Labels = map[string]string{pmcorev1alpha1.ManagedBindingLabel: "true"}
	}
}

// ruled names the rules that ask for the binding, as a sync leaves it.
func ruled(rules ...string) bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) {
		b.Annotations = map[string]string{pmcorev1alpha1.BindingRulesAnnotation: strings.Join(rules, ",")}
	}
}

func withClaims(claims ...kcpapisv1alpha2.AcceptablePermissionClaim) bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) { b.Spec.PermissionClaims = claims }
}

// held gives the binding a finalizer, so that deleting it leaves it there
// with a deletion timestamp, as kcp does.
func held() bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) { b.Finalizers = []string{testFinalizer} }
}

// beingDeleted makes the binding one that is being deleted.
func beingDeleted() bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) {
		b.Finalizers = []string{testFinalizer}
		now := metav1.NewTime(time.Now().Add(-time.Minute))
		b.DeletionTimestamp = &now
	}
}

func createdAt(t time.Time) bindingOpt {
	return func(b *kcpapisv1alpha2.APIBinding) { b.CreationTimestamp = metav1.NewTime(t) }
}

func binding(name string, ref pmcorev1alpha1.ExportReference, opts ...bindingOpt) *kcpapisv1alpha2.APIBinding {
	b := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{Name: ref.Name, Path: ref.Path},
			},
		},
	}
	for _, o := range opts {
		o(b)
	}
	return b
}

// boundBootstrap is the binding that enrols the workspace, as a settled sync
// leaves it.
func boundBootstrap() *kcpapisv1alpha2.APIBinding {
	return binding(bootstrapRef.Name, bootstrapRef, managed(), bound(),
		withClaims(accepted("apis.kcp.io", "apibindings", "", "get", "list", "watch")))
}

type ruleOpt func(*pmcorev1alpha1.APIBindingRule)

func required() ruleOpt {
	return func(r *pmcorev1alpha1.APIBindingRule) { r.Spec.Required = true }
}

func listed(claims ...pmcorev1alpha1.PermissionClaim) ruleOpt {
	return func(r *pmcorev1alpha1.APIBindingRule) {
		for i := range r.Spec.Bindings {
			r.Spec.Bindings[i].PermissionClaims = pmcorev1alpha1.ClaimsAcceptance{Policy: pmcorev1alpha1.ClaimsPolicyListed, Claims: claims}
		}
	}
}

func replaces(refs ...pmcorev1alpha1.ExportReference) ruleOpt {
	return func(r *pmcorev1alpha1.APIBindingRule) {
		for i := range r.Spec.Bindings {
			r.Spec.Bindings[i].Replaces = refs
		}
	}
}

func selecting(terms ...pmcorev1alpha1.WorkspaceSelectorTerm) ruleOpt {
	return func(r *pmcorev1alpha1.APIBindingRule) { r.Spec.Selector = terms }
}

// rule returns a rule that makes the test workspace bind the exports.
func rule(name string, exports []pmcorev1alpha1.ExportReference, opts ...ruleOpt) pmcorev1alpha1.APIBindingRule {
	r := pmcorev1alpha1.APIBindingRule{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: pmcorev1alpha1.APIBindingRuleSpec{
			Selector: []pmcorev1alpha1.WorkspaceSelectorTerm{{Paths: []string{testWorkspace}}},
		},
	}
	for _, e := range exports {
		r.Spec.Bindings = append(r.Spec.Bindings, pmcorev1alpha1.RuleBinding{Export: e})
	}
	for _, o := range opts {
		o(&r)
	}
	return r
}

func refs(rs ...pmcorev1alpha1.ExportReference) []pmcorev1alpha1.ExportReference { return rs }

// recorder records the writes that reach a fake client, and lets a test
// make them fail.
type recorder struct {
	mu  sync.Mutex
	ops []string

	// fail returns the error of the write op ("create", "patch", "update",
	// "delete", "status-patch", "status-update") on the object, nil to let it
	// through.
	fail func(op string, obj ctrlruntimeclient.Object) error
	// afterPatch runs on the object a patch returned.
	afterPatch func(obj ctrlruntimeclient.Object)
	// listErr fails every list.
	listErr error
}

func (r *recorder) record(op string, obj ctrlruntimeclient.Object) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		if err := r.fail(op, obj); err != nil {
			r.ops = append(r.ops, op+"!"+" "+obj.GetName())
			return err
		}
	}
	r.ops = append(r.ops, op+" "+obj.GetName())
	return nil
}

// take returns the writes since the last call, sorted.
func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.ops
	r.ops = nil
	slices.Sort(out)
	return out
}

// newClient returns a fake client of a workspace holding objs, and the
// recorder of its writes. LogicalCluster and APIBindingRule have a status
// subresource; the status of an APIBinding is written with the object, which
// is how the tests stand in for kcp.
func newClient(t *testing.T, objs ...ctrlruntimeclient.Object) (ctrlruntimeclient.Client, *recorder) {
	t.Helper()
	rec := &recorder{}
	cl := fake.NewClientBuilder().
		WithScheme(testScheme(t)).
		WithObjects(objs...).
		WithStatusSubresource(&kcpcorev1alpha1.LogicalCluster{}, &pmcorev1alpha1.APIBindingRule{}).
		WithInterceptorFuncs(interceptor.Funcs{
			List: func(ctx context.Context, c ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
				if rec.listErr != nil {
					return rec.listErr
				}
				return c.List(ctx, list, opts...)
			},
			Create: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
				if err := rec.record("create", obj); err != nil {
					return err
				}
				return c.Create(ctx, obj, opts...)
			},
			Update: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.UpdateOption) error {
				if err := rec.record("update", obj); err != nil {
					return err
				}
				return c.Update(ctx, obj, opts...)
			},
			Patch: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.PatchOption) error {
				if err := rec.record("patch", obj); err != nil {
					return err
				}
				if err := c.Patch(ctx, obj, patch, opts...); err != nil {
					return err
				}
				if rec.afterPatch != nil {
					rec.afterPatch(obj)
				}
				return nil
			},
			Delete: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.DeleteOption) error {
				if err := rec.record("delete", obj); err != nil {
					return err
				}
				return c.Delete(ctx, obj, opts...)
			},
			SubResourceUpdate: func(ctx context.Context, c ctrlruntimeclient.Client, sub string, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.SubResourceUpdateOption) error {
				if err := rec.record(sub+"-update", obj); err != nil {
					return err
				}
				return c.SubResource(sub).Update(ctx, obj, opts...)
			},
			SubResourcePatch: func(ctx context.Context, c ctrlruntimeclient.Client, sub string, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.SubResourcePatchOption) error {
				if err := rec.record(sub+"-patch", obj); err != nil {
					return err
				}
				return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()
	return cl, rec
}

func getBinding(t *testing.T, cl ctrlruntimeclient.Client, name string) *kcpapisv1alpha2.APIBinding {
	t.Helper()
	b := &kcpapisv1alpha2.APIBinding{}
	require.NoError(t, cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, b))
	return b
}

func bindingNames(t *testing.T, cl ctrlruntimeclient.Client) []string {
	t.Helper()
	list := &kcpapisv1alpha2.APIBindingList{}
	require.NoError(t, cl.List(t.Context(), list))
	names := make([]string, 0, len(list.Items))
	for _, b := range list.Items {
		names = append(names, b.Name)
	}
	slices.Sort(names)
	return names
}

// bindAll stands in for kcp: it binds every APIBinding that is not being
// deleted. The recorder forgets these writes.
func bindAll(t *testing.T, cl ctrlruntimeclient.Client, rec *recorder) {
	t.Helper()
	list := &kcpapisv1alpha2.APIBindingList{}
	require.NoError(t, cl.List(t.Context(), list))
	for i := range list.Items {
		b := &list.Items[i]
		if b.DeletionTimestamp != nil || b.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
			continue
		}
		b.Status.Phase = kcpapisv1alpha2.APIBindingPhaseBound
		require.NoError(t, cl.Update(t.Context(), b))
	}
	rec.take()
}

// release removes the finalizer of a binding that is being deleted, which
// lets it go.
func release(t *testing.T, cl ctrlruntimeclient.Client, rec *recorder, name string) {
	t.Helper()
	b := getBinding(t, cl, name)
	b.Finalizers = nil
	require.NoError(t, cl.Update(t.Context(), b))
	rec.take()
}
