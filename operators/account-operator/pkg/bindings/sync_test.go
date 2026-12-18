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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	conditionsv1alpha1 "github.com/kcp-dev/sdk/apis/third_party/conditions/apis/conditions/v1alpha1"
)

const (
	phaseBound = string(kcpapisv1alpha2.APIBindingPhaseBound)
	legacyA    = "a.example.io-x7k2p"
)

func newEngine(p Platform, normalize bool) *Engine {
	return &Engine{Platform: p, System: testSystem, NormalizeNames: normalize}
}

func syncOnce(t *testing.T, e *Engine, cl ctrlruntimeclient.Client) (SyncResult, error) {
	t.Helper()
	return e.Sync(t.Context(), cl, cl, testWS())
}

func mustSync(t *testing.T, e *Engine, cl ctrlruntimeclient.Client) SyncResult {
	t.Helper()
	res, err := syncOnce(t, e, cl)
	require.NoError(t, err)
	return res
}

// bootstrapBound is what a sync reports of the bound bootstrap binding.
func bootstrapBound() ManagedBinding {
	return ManagedBinding{Export: bootstrapRef, Binding: bootstrapRef.Name, Required: true, Phase: phaseBound}
}

// find returns what the result says of the export.
func find(t *testing.T, res SyncResult, ref pmcorev1alpha1.ExportReference) ManagedBinding {
	t.Helper()
	for _, b := range res.Bindings {
		if b.Export == ref {
			return b
		}
	}
	require.Failf(t, "no binding in the result", "export %v, result %+v", ref, res.Bindings)
	return ManagedBinding{}
}

func TestBootstrapExport(t *testing.T) {
	t.Parallel()
	e := &Engine{System: "root:elsewhere"}
	assert.Equal(t, pmcorev1alpha1.ExportReference{Name: "bindings.core.platform-mesh.io", Path: "root:elsewhere"}, e.BootstrapExport())
}

func TestSync_EmptyWorkspace(t *testing.T) {
	t.Parallel()

	p := newPlatform(
		rule("r-required", refs(exportA), required()),
		rule("r-optional", refs(exportA, exportB)),
	)
	p.addExport(exportA, exportClaim("", "configmaps", "", "get", "list"))
	p.addExport(exportB)
	e := newEngine(p, true)
	cl, rec := newClient(t)

	res := mustSync(t, e, cl)
	assert.Equal(t, SyncResult{
		Bindings: []ManagedBinding{
			{Export: bootstrapRef, Binding: bootstrapRef.Name, Required: true, Phase: "Pending"},
			{Export: exportA, Binding: exportA.Name, Rules: []string{"r-optional", "r-required"}, Required: true, Phase: "Pending"},
			{Export: exportB, Binding: exportB.Name, Rules: []string{"r-optional"}, Phase: "Pending"},
		},
		RequiredBound: false,
		AllBound:      false,
		Settled:       false,
	}, res)
	assert.Equal(t, []string{"create a.example.io", "create b.example.io", "create bindings.core.platform-mesh.io"}, rec.take())

	a := getBinding(t, cl, exportA.Name)
	assert.Equal(t, map[string]string{pmcorev1alpha1.ManagedBindingLabel: "true"}, a.Labels)
	assert.Equal(t, &kcpapisv1alpha2.ExportBindingReference{Name: exportA.Name, Path: exportA.Path}, a.Spec.Reference.Export)
	assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("", "configmaps", "", "get", "list")}, a.Spec.PermissionClaims)
	assert.Empty(t, a.Spec.DeletionPolicy)

	boot := getBinding(t, cl, bootstrapRef.Name)
	assert.Equal(t, "true", boot.Labels[pmcorev1alpha1.ManagedBindingLabel])
	assert.Equal(t, &kcpapisv1alpha2.ExportBindingReference{Name: bootstrapRef.Name, Path: testSystem}, boot.Spec.Reference.Export)
	assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("apis.kcp.io", "apibindings", "", "get", "list", "watch")}, boot.Spec.PermissionClaims)

	assert.Empty(t, getBinding(t, cl, exportB.Name).Spec.PermissionClaims)

	// Not bound yet: nothing to do but wait, and nothing in flight.
	res = mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.False(t, res.RequiredBound)
	assert.False(t, res.AllBound)
	assert.True(t, res.Settled)

	bindAll(t, cl, rec)
	res = mustSync(t, e, cl)
	assert.Equal(t, SyncResult{
		Bindings: []ManagedBinding{
			bootstrapBound(),
			{Export: exportA, Binding: exportA.Name, Rules: []string{"r-optional", "r-required"}, Required: true, Phase: phaseBound},
			{Export: exportB, Binding: exportB.Name, Rules: []string{"r-optional"}, Phase: phaseBound},
		},
		RequiredBound: true,
		AllBound:      true,
		Settled:       true,
	}, res)
	assert.Empty(t, rec.take(), "a settled workspace is not written to")
}

func TestSync_NoRules(t *testing.T) {
	t.Parallel()

	cl, rec := newClient(t)
	res := mustSync(t, newEngine(newPlatform(), false), cl)
	assert.Equal(t, []string{"create bindings.core.platform-mesh.io"}, rec.take())
	require.Len(t, res.Bindings, 1)
	assert.Equal(t, bootstrapRef, res.Bindings[0].Export)
	assert.True(t, res.Bindings[0].Required)
	assert.False(t, res.RequiredBound)
}

func TestSync_OptionalBindingNotBound(t *testing.T) {
	t.Parallel()

	p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
	failed := binding(exportA.Name, exportA, managed(), ruled("r"))
	failed.Status.Phase = kcpapisv1alpha2.APIBindingPhaseBinding
	failed.Status.Conditions = conditionsv1alpha1.Conditions{
		{Type: "InitialBindingCompleted", Status: corev1.ConditionTrue, Message: "fine"},
		{Type: "APIExportValid", Status: corev1.ConditionFalse},
		{Type: "BindingUpToDate", Status: corev1.ConditionFalse, Message: "naming conflict"},
		{Type: "Other", Status: corev1.ConditionFalse, Message: "second"},
	}
	cl, rec := newClient(t, boundBootstrap(), failed)

	res := mustSync(t, newEngine(p, true), cl)
	assert.Equal(t, SyncResult{
		Bindings: []ManagedBinding{
			bootstrapBound(),
			{Export: exportA, Binding: exportA.Name, Rules: []string{"r"}, Phase: "Binding", Message: "naming conflict"},
		},
		RequiredBound: true,
		AllBound:      false,
		Settled:       true,
	}, res)
	assert.Empty(t, rec.take())
}

func TestSync_LegacyNameAdoptedInPlace(t *testing.T) {
	t.Parallel()

	p := newPlatform(rule("r", refs(exportA), required()))
	p.addExport(exportA, exportClaim("", "configmaps", "", "get", "list"), exportClaim("", "secrets", "", "get"))
	legacy := binding(legacyA, exportA, bound(), withClaims(
		withLabelSelector(rejected("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
	))
	legacy.Labels = map[string]string{"other": "label"}
	cl, rec := newClient(t, boundBootstrap(), legacy)
	e := newEngine(p, false)

	res := mustSync(t, e, cl)
	assert.Equal(t, SyncResult{
		Bindings: []ManagedBinding{
			bootstrapBound(),
			{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Required: true, Phase: phaseBound},
		},
		RequiredBound: true,
		AllBound:      true,
		Settled:       true,
	}, res)
	assert.Equal(t, []string{"patch " + legacyA}, rec.take())
	assert.Equal(t, []string{legacyA, bootstrapRef.Name}, bindingNames(t, cl))

	got := getBinding(t, cl, legacyA)
	assert.Equal(t, map[string]string{"other": "label", pmcorev1alpha1.ManagedBindingLabel: "true"}, got.Labels)
	assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
		withLabelSelector(accepted("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
		accepted("", "secrets", "", "get"),
	}, got.Spec.PermissionClaims)
	assert.Empty(t, got.Spec.DeletionPolicy)
	assert.Equal(t, kcpapisv1alpha2.APIBindingPhaseBound, got.Status.Phase)

	res = mustSync(t, e, cl)
	assert.True(t, res.Settled)
	assert.Empty(t, rec.take(), "an adopted binding is not written to again")
}

func TestSync_LegacyNameReplacedByCanonical(t *testing.T) {
	t.Parallel()

	// The rule accepts configmaps only: nothing covers the secrets claim
	// somebody rejected.
	p := newPlatform(rule("r", refs(exportA), listed(pmcorev1alpha1.PermissionClaim{Resource: "configmaps"})))
	p.addExport(exportA, exportClaim("", "configmaps", "", "get", "list"), exportClaim("", "secrets", "", "get"))
	legacyClaims := []kcpapisv1alpha2.AcceptablePermissionClaim{
		withLabelSelector(accepted("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
		rejected("", "secrets", "", "get"),
	}
	cl, rec := newClient(t, boundBootstrap(), binding(legacyA, exportA, bound(), held(), withClaims(legacyClaims...)))
	e := newEngine(p, true)

	// Pass 1: the successor is created with the claims of the old binding,
	// which stays as it is.
	res := mustSync(t, e, cl)
	assert.Equal(t, []string{"create a.example.io"}, rec.take())
	assert.Equal(t, ManagedBinding{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Phase: phaseBound}, find(t, res, exportA))
	assert.False(t, res.Settled)
	assert.True(t, res.RequiredBound)
	assert.True(t, res.AllBound)

	canonical := getBinding(t, cl, exportA.Name)
	assert.Equal(t, "true", canonical.Labels[pmcorev1alpha1.ManagedBindingLabel])
	assert.Equal(t, &kcpapisv1alpha2.ExportBindingReference{Name: exportA.Name, Path: exportA.Path}, canonical.Spec.Reference.Export)
	assert.Equal(t, legacyClaims, canonical.Spec.PermissionClaims)

	old := getBinding(t, cl, legacyA)
	assert.Nil(t, old.DeletionTimestamp)
	assert.Empty(t, old.Spec.DeletionPolicy)
	assert.Equal(t, legacyClaims, old.Spec.PermissionClaims)

	// Pass 2: both are there. The old one is handed over.
	res = mustSync(t, e, cl)
	assert.Equal(t, []string{"delete " + legacyA, "patch " + legacyA}, rec.take())
	// Until the successor has taken over, the binding that still serves the
	// APIs is the one reported: the export does not look unbound.
	assert.Equal(t, ManagedBinding{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Phase: "Bound"}, find(t, res, exportA))
	assert.False(t, res.Settled)

	old = getBinding(t, cl, legacyA)
	assert.Equal(t, kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor, old.Spec.DeletionPolicy)
	assert.NotNil(t, old.DeletionTimestamp)
	assert.Nil(t, getBinding(t, cl, exportA.Name).DeletionTimestamp)

	// While kcp holds the old one, the sync waits and writes nothing.
	bindAll(t, cl, rec)
	res = mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.False(t, res.Settled)
	assert.Equal(t, phaseBound, find(t, res, exportA).Phase)

	// Pass 3: the old one is gone.
	release(t, cl, rec, legacyA)
	res = mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.Equal(t, SyncResult{
		Bindings: []ManagedBinding{
			bootstrapBound(),
			{Export: exportA, Binding: exportA.Name, Rules: []string{"r"}, Phase: phaseBound},
		},
		RequiredBound: true,
		AllBound:      true,
		Settled:       true,
	}, res)
	assert.Equal(t, []string{exportA.Name, bootstrapRef.Name}, bindingNames(t, cl))
	assert.Equal(t, legacyClaims, getBinding(t, cl, exportA.Name).Spec.PermissionClaims)
}

func TestSync_LegacyNameNotBoundIsNotRenamed(t *testing.T) {
	t.Parallel()

	p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
	cl, rec := newClient(t, boundBootstrap(), binding(legacyA, exportA))
	e := newEngine(p, true)

	res := mustSync(t, e, cl)
	assert.Equal(t, []string{"patch " + legacyA}, rec.take(), "adopted in place")
	assert.Equal(t, ManagedBinding{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Phase: "Pending"}, find(t, res, exportA))
	assert.True(t, res.Settled)
	assert.False(t, res.AllBound)
	assert.Equal(t, []string{legacyA, bootstrapRef.Name}, bindingNames(t, cl))
	assert.Equal(t, "true", getBinding(t, cl, legacyA).Labels[pmcorev1alpha1.ManagedBindingLabel])
}

func TestSync_LegacyBootstrapBindingIsRenamed(t *testing.T) {
	t.Parallel()

	legacy := bootstrapRef.Name + "-abcde"
	cl, rec := newClient(t, binding(legacy, bootstrapRef, bound()))
	e := newEngine(newPlatform(), true)

	for range 4 {
		mustSync(t, e, cl)
		bindAll(t, cl, rec)
	}
	res := mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.Equal(t, SyncResult{
		Bindings:      []ManagedBinding{bootstrapBound()},
		RequiredBound: true, AllBound: true, Settled: true,
	}, res)
	assert.Equal(t, []string{bootstrapRef.Name}, bindingNames(t, cl))
}

func TestSync_CanonicalNameTaken(t *testing.T) {
	t.Parallel()

	// Somebody named a binding of another export like export A.
	squatter := func() *kcpapisv1alpha2.APIBinding { return binding(exportA.Name, exportB, bound()) }

	t.Run("nothing to adopt", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA), required())).addExport(exportA)
		cl, rec := newClient(t, boundBootstrap(), squatter())

		res := mustSync(t, newEngine(p, true), cl)
		assert.Empty(t, rec.take())
		assert.Equal(t, ManagedBinding{
			Export: exportA, Rules: []string{"r"}, Required: true, Phase: PhaseMissing,
			Message: "the name a.example.io is taken by an APIBinding of another APIExport",
		}, find(t, res, exportA))
		assert.False(t, res.RequiredBound)
		assert.False(t, res.AllBound)
		assert.True(t, res.Settled)
		assert.Empty(t, res.Stale)
		assert.Equal(t, exportB.Name, getBinding(t, cl, exportA.Name).Spec.Reference.Export.Name)
	})

	for _, normalize := range []bool{true, false} {
		t.Run("legacy binding is adopted", func(t *testing.T) {
			t.Parallel()
			p := newPlatform(rule("r", refs(exportA), required())).addExport(exportA)
			cl, rec := newClient(t, boundBootstrap(), squatter(), binding(legacyA, exportA, bound()))

			res := mustSync(t, newEngine(p, normalize), cl)
			assert.Equal(t, []string{"patch " + legacyA}, rec.take())
			want := ManagedBinding{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Required: true, Phase: phaseBound}
			if normalize {
				want.Message = "cannot rename to a.example.io: the name is taken by an APIBinding of another APIExport"
			}
			assert.Equal(t, want, find(t, res, exportA))
			assert.True(t, res.RequiredBound)
			assert.True(t, res.AllBound)
			assert.True(t, res.Settled)

			assert.Equal(t, []string{exportA.Name, legacyA, bootstrapRef.Name}, bindingNames(t, cl))
			assert.Equal(t, "true", getBinding(t, cl, legacyA).Labels[pmcorev1alpha1.ManagedBindingLabel])
			taken := getBinding(t, cl, exportA.Name)
			assert.Nil(t, taken.DeletionTimestamp)
			assert.Empty(t, taken.Labels)
			assert.Empty(t, taken.Spec.DeletionPolicy)
		})
	}
}

func TestSync_TwoLegacyBindingsOfOneExport(t *testing.T) {
	t.Parallel()

	p := newPlatform(rule("r", refs(exportA)))
	p.addExport(exportA, exportClaim("", "configmaps", "", "get"))
	// The bound one is the one that serves, whatever its name or age.
	serving := []kcpapisv1alpha2.AcceptablePermissionClaim{
		withLabelSelector(accepted("", "configmaps", "", "get"), map[string]string{"serving": "yes"}),
	}
	cl, rec := newClient(t, boundBootstrap(),
		binding("a.example.io-11111", exportA, createdAt(time.Now().Add(-time.Hour))),
		binding("a.example.io-22222", exportA, bound(), createdAt(time.Now()), withClaims(serving...)),
	)
	e := newEngine(p, true)

	res := mustSync(t, e, cl)
	assert.Equal(t, []string{"create a.example.io"}, rec.take())
	assert.Equal(t, "a.example.io-22222", find(t, res, exportA).Binding)
	assert.False(t, res.Settled)
	assert.Equal(t, serving, getBinding(t, cl, exportA.Name).Spec.PermissionClaims)

	res = mustSync(t, e, cl)
	assert.Equal(t, []string{
		"delete a.example.io-11111", "delete a.example.io-22222",
		"patch a.example.io-11111", "patch a.example.io-22222",
	}, rec.take())
	assert.False(t, res.Settled)

	bindAll(t, cl, rec)
	res = mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.True(t, res.Settled)
	assert.True(t, res.AllBound)
	assert.Equal(t, exportA.Name, find(t, res, exportA).Binding)
	assert.Equal(t, []string{exportA.Name, bootstrapRef.Name}, bindingNames(t, cl))
}

func TestSync_CanonicalAndLegacyHandsOverWithoutRenaming(t *testing.T) {
	t.Parallel()

	// Two bindings of one export cannot both bind: the one named after the
	// export stays, whether names are normalized or not.
	p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
	already := binding("a.example.io-22222", exportA, held())
	already.Spec.DeletionPolicy = kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor
	cl, rec := newClient(t, boundBootstrap(),
		binding(exportA.Name, exportA, managed(), ruled("r"), bound()),
		binding("a.example.io-11111", exportA, held()),
		already,
	)

	res := mustSync(t, newEngine(p, false), cl)
	assert.Equal(t, []string{
		"delete a.example.io-11111", "delete a.example.io-22222",
		"patch a.example.io-11111",
	}, rec.take(), "a binding that waits for its successor already is not patched")
	assert.False(t, res.Settled)
	assert.Equal(t, ManagedBinding{Export: exportA, Binding: exportA.Name, Rules: []string{"r"}, Phase: phaseBound}, find(t, res, exportA))
	for _, name := range []string{"a.example.io-11111", "a.example.io-22222"} {
		b := getBinding(t, cl, name)
		assert.NotNil(t, b.DeletionTimestamp)
		assert.Equal(t, kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor, b.Spec.DeletionPolicy)
	}
}

func TestSync_HandOverRefusedWhenDeletionPolicyIsDropped(t *testing.T) {
	t.Parallel()

	p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
	cl, rec := newClient(t, boundBootstrap(),
		binding(exportA.Name, exportA, managed(), ruled("r"), bound()),
		binding(legacyA, exportA, bound()),
	)
	// A kcp that does not know deletionPolicy answers without it.
	rec.afterPatch = func(obj ctrlruntimeclient.Object) {
		obj.(*kcpapisv1alpha2.APIBinding).Spec.DeletionPolicy = ""
	}

	res, err := syncOnce(t, newEngine(p, true), cl)
	require.ErrorContains(t, err, "kcp did not keep deletionPolicy WaitForSuccessor")
	require.ErrorContains(t, err, legacyA)
	assert.Equal(t, []string{"patch " + legacyA}, rec.take(), "the binding is not deleted")
	assert.False(t, res.Settled)
	assert.Nil(t, getBinding(t, cl, legacyA).DeletionTimestamp)
}

func TestSync_BindingBeingDeleted(t *testing.T) {
	t.Parallel()

	p := newPlatform(rule("r", refs(exportA), required())).addExport(exportA)
	cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, managed(), bound(), beingDeleted()))

	res := mustSync(t, newEngine(p, true), cl)
	assert.Empty(t, rec.take())
	assert.Equal(t, ManagedBinding{
		Export: exportA, Rules: []string{"r"}, Required: true, Phase: PhaseMissing,
		Message: "an APIBinding of the export is being deleted",
	}, find(t, res, exportA))
	assert.False(t, res.Settled)
	assert.False(t, res.RequiredBound)
	assert.False(t, res.AllBound)
	assert.Empty(t, res.Stale)
}

func TestSync_ExportMissing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		required bool
	}{
		{name: "required", required: true},
		{name: "optional", required: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := rule("r", refs(exportA))
			r.Spec.Required = tt.required
			cl, rec := newClient(t, boundBootstrap())

			res := mustSync(t, newEngine(newPlatform(r), true), cl)
			assert.Empty(t, rec.take())
			assert.Equal(t, SyncResult{
				Bindings: []ManagedBinding{
					bootstrapBound(),
					{
						Export: exportA, Rules: []string{"r"}, Required: tt.required, Phase: PhaseMissing,
						Message: "APIExport root:providers:a:a.example.io does not exist",
					},
				},
				RequiredBound: !tt.required,
				AllBound:      false,
				Settled:       true,
			}, res)
		})
	}

	t.Run("an existing binding is reported and left alone", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, boundBootstrap(), binding(legacyA, exportA, bound(), withClaims(rejected("", "configmaps", "", "get"))))

		res := mustSync(t, newEngine(newPlatform(rule("r", refs(exportA), required())), true), cl)
		assert.Empty(t, rec.take())
		assert.Equal(t, ManagedBinding{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Required: true, Phase: phaseBound}, find(t, res, exportA))
		assert.True(t, res.RequiredBound)
		assert.True(t, res.AllBound)
		assert.True(t, res.Settled)
		assert.Empty(t, getBinding(t, cl, legacyA).Labels)
	})

	t.Run("the bootstrap export", func(t *testing.T) {
		t.Parallel()
		p := newPlatform()
		delete(p.exports, bootstrapRef)
		cl, rec := newClient(t)

		res := mustSync(t, newEngine(p, true), cl)
		assert.Empty(t, rec.take())
		assert.False(t, res.RequiredBound)
		assert.True(t, res.Settled)
		require.Len(t, res.Bindings, 1)
		assert.Equal(t, PhaseMissing, res.Bindings[0].Phase)
		assert.Contains(t, res.Bindings[0].Message, "does not exist")
	})
}

func TestSync_ClaimsDrift(t *testing.T) {
	t.Parallel()

	p := func() *fakePlatform {
		return newPlatform(rule("r", refs(exportA))).
			addExport(exportA, exportClaim("", "configmaps", "", "get", "list"), exportClaim("", "secrets", "", "get"))
	}

	t.Run("a rejected claim is accepted again", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, managed(), bound(), withClaims(
			withLabelSelector(rejected("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
			accepted("", "secrets", "", "get"),
			rejected("", "pods", "", "get"),
		)))

		res := mustSync(t, newEngine(p(), true), cl)
		assert.Equal(t, []string{"patch a.example.io"}, rec.take())
		assert.True(t, res.Settled)
		assert.True(t, res.AllBound)
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
			withLabelSelector(accepted("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
			accepted("", "secrets", "", "get"),
			rejected("", "pods", "", "get"),
		}, getBinding(t, cl, exportA.Name).Spec.PermissionClaims)
	})

	t.Run("a claim the export added is accepted", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, managed(), bound(), withClaims(
			accepted("", "configmaps", "", "get", "list"),
		)))

		mustSync(t, newEngine(p(), true), cl)
		assert.Equal(t, []string{"patch a.example.io"}, rec.take())
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
			accepted("", "configmaps", "", "get", "list"),
			accepted("", "secrets", "", "get"),
		}, getBinding(t, cl, exportA.Name).Spec.PermissionClaims)
	})

	t.Run("equal claims in another order are not written", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, managed(), ruled("r"), bound(), withClaims(
			accepted("", "secrets", "", "get"),
			accepted("", "configmaps", "", "list", "get"),
		)))

		res := mustSync(t, newEngine(p(), true), cl)
		assert.Empty(t, rec.take())
		assert.True(t, res.Settled)
	})

	t.Run("the label alone is restored", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, bound(), withClaims(
			accepted("", "configmaps", "", "get", "list"),
			accepted("", "secrets", "", "get"),
		)))

		mustSync(t, newEngine(p(), true), cl)
		assert.Equal(t, []string{"patch a.example.io"}, rec.take())
		assert.Equal(t, "true", getBinding(t, cl, exportA.Name).Labels[pmcorev1alpha1.ManagedBindingLabel])
	})
}

func TestSync_Stale(t *testing.T) {
	t.Parallel()

	gone1 := pmcorev1alpha1.ExportReference{Name: "z.example.io", Path: "root:providers:a"}
	gone2 := pmcorev1alpha1.ExportReference{Name: "c.example.io", Path: "root:providers:z"}
	noExport := binding("no-export", exportB, managed())
	noExport.Spec.Reference.Export = nil

	cl, rec := newClient(t, boundBootstrap(),
		binding(exportA.Name, exportA, managed(), ruled("r"), bound()),
		binding("stale-2", gone1, managed(), ruled("gone"), bound()),
		binding("stale-1", gone1, managed()),
		binding(gone2.Name, gone2, managed(), bound()),
		binding("stale-going", gone1, managed(), beingDeleted()),
		binding("by-hand", exportB, bound()),
		noExport,
	)
	p := newPlatform(rule("r", refs(exportA))).addExport(exportA).addExport(exportB)

	e := newEngine(p, true)
	res := mustSync(t, e, cl)
	assert.Equal(t, []string{"patch c.example.io", "patch stale-1", "patch stale-2"}, rec.take(), "stale bindings are marked, not deleted")
	for _, name := range []string{gone2.Name, "stale-1", "stale-2"} {
		assert.Equal(t, map[string]string{pmcorev1alpha1.StaleBindingAnnotation: "true"}, getBinding(t, cl, name).Annotations)
	}
	for _, name := range []string{"by-hand", "no-export", "stale-going"} {
		assert.NotContains(t, getBinding(t, cl, name).Annotations, pmcorev1alpha1.StaleBindingAnnotation)
	}
	// Marked once.
	again := mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.Equal(t, res.Stale, again.Stale)
	assert.Equal(t, []StaleBinding{
		{Export: gone1, Binding: "stale-1"},
		{Export: gone1, Binding: "stale-2"},
		{Export: gone2, Binding: gone2.Name},
	}, res.Stale)
	assert.Len(t, res.Bindings, 2)
	assert.True(t, res.Settled)
	assert.True(t, res.AllBound)
	assert.Len(t, bindingNames(t, cl), 8)
}

func TestSync_Replaces(t *testing.T) {
	t.Parallel()

	oldRef := pmcorev1alpha1.ExportReference{Name: "old.example.io", Path: "root:providers:old"}
	successor := func() pmcorev1alpha1.APIBindingRule { return rule("new", refs(exportA), replaces(oldRef)) }

	t.Run("successor present", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(successor()).addExport(exportA).addExport(oldRef)
		cl, rec := newClient(t, boundBootstrap(),
			binding(exportA.Name, exportA, managed(), ruled("new"), bound()),
			binding(oldRef.Name, oldRef, managed(), bound(), held()),
			binding("old-by-hand", oldRef, held()),
		)
		e := newEngine(p, false)

		res := mustSync(t, e, cl)
		assert.Equal(t, []string{
			"delete old-by-hand", "delete old.example.io",
			"patch old-by-hand", "patch old.example.io",
		}, rec.take())
		assert.False(t, res.Settled)
		assert.True(t, res.AllBound)
		assert.Empty(t, res.Stale, "a binding that is being replaced is not stale")
		assert.Len(t, res.Bindings, 2, "the replaced export is not a wanted one")
		for _, name := range []string{oldRef.Name, "old-by-hand"} {
			b := getBinding(t, cl, name)
			assert.Equal(t, kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor, b.Spec.DeletionPolicy)
			assert.NotNil(t, b.DeletionTimestamp)
		}
		assert.Nil(t, getBinding(t, cl, exportA.Name).DeletionTimestamp)

		// While kcp holds them, nothing is written and the sync is not done.
		res = mustSync(t, e, cl)
		assert.Empty(t, rec.take())
		assert.False(t, res.Settled)
		assert.Empty(t, res.Stale)

		release(t, cl, rec, oldRef.Name)
		release(t, cl, rec, "old-by-hand")
		res = mustSync(t, e, cl)
		assert.Empty(t, rec.take())
		assert.True(t, res.Settled)
		assert.Equal(t, []string{exportA.Name, bootstrapRef.Name}, bindingNames(t, cl))
	})

	t.Run("successor created in this sync", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(successor()).addExport(exportA).addExport(oldRef)
		cl, rec := newClient(t, boundBootstrap(), binding(oldRef.Name, oldRef, managed(), bound(), held()))

		res := mustSync(t, newEngine(p, false), cl)
		assert.Equal(t, []string{"create a.example.io", "delete old.example.io", "patch old.example.io"}, rec.take())
		assert.False(t, res.Settled)
		assert.Equal(t, kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor, getBinding(t, cl, oldRef.Name).Spec.DeletionPolicy)
	})

	t.Run("another rule still wants the replaced export", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(successor(), rule("keep", refs(oldRef))).addExport(exportA).addExport(oldRef)
		cl, rec := newClient(t, boundBootstrap(),
			binding(exportA.Name, exportA, managed(), ruled("new"), bound()),
			binding(oldRef.Name, oldRef, managed(), ruled("keep"), bound()),
		)

		res := mustSync(t, newEngine(p, false), cl)
		assert.Empty(t, rec.take())
		assert.True(t, res.Settled)
		assert.True(t, res.AllBound)
		assert.Empty(t, res.Stale)
		assert.Len(t, res.Bindings, 3)
		old := getBinding(t, cl, oldRef.Name)
		assert.Nil(t, old.DeletionTimestamp)
		assert.Empty(t, old.Spec.DeletionPolicy)
	})

	t.Run("not before the successor is there", func(t *testing.T) {
		t.Parallel()
		// The export of the successor does not exist, so it cannot be bound.
		p := newPlatform(successor()).addExport(oldRef)
		cl, rec := newClient(t, boundBootstrap(), binding(oldRef.Name, oldRef, managed(), bound()))

		res := mustSync(t, newEngine(p, false), cl)
		assert.Equal(t, []string{"patch old.example.io"}, rec.take(), "no rule asks for it: stale, and nothing else")
		assert.Equal(t, PhaseMissing, find(t, res, exportA).Phase)
		assert.Empty(t, find(t, res, exportA).Binding)
		old := getBinding(t, cl, oldRef.Name)
		assert.Nil(t, old.DeletionTimestamp)
		assert.Empty(t, old.Spec.DeletionPolicy)
	})

	t.Run("not while the name of the successor is taken", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(successor()).addExport(exportA).addExport(oldRef)
		cl, rec := newClient(t, boundBootstrap(),
			binding(exportA.Name, exportB, bound()),
			binding(oldRef.Name, oldRef, managed(), bound()),
		)

		mustSync(t, newEngine(p, false), cl)
		assert.Equal(t, []string{"patch old.example.io"}, rec.take(), "no rule asks for it: stale, and nothing else")
		assert.Nil(t, getBinding(t, cl, oldRef.Name).DeletionTimestamp)
	})

	t.Run("nothing to replace", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(successor()).addExport(exportA)
		cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, managed(), ruled("new"), bound()))

		res := mustSync(t, newEngine(p, false), cl)
		assert.Empty(t, rec.take())
		assert.True(t, res.Settled)
	})
}

func TestCanonicalNames(t *testing.T) {
	t.Parallel()

	hashed := func(ref pmcorev1alpha1.ExportReference) string {
		sum := sha256.Sum256([]byte(ref.Path))
		return ref.Name + "-" + hex.EncodeToString(sum[:])[:5]
	}
	first := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:a"}
	second := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:b"}
	third := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:c"}

	want := map[pmcorev1alpha1.ExportReference]string{
		bootstrapRef: bootstrapRef.Name,
		exportA:      exportA.Name,
		first:        "widgets.example.io",
		second:       hashed(second),
		third:        hashed(third),
	}
	assert.Equal(t, want, canonicalNames([]Wanted{{Export: bootstrapRef}, {Export: first}, {Export: exportA}, {Export: second}, {Export: third}}, newBindingState(nil, "")))
	assert.Equal(t, want, canonicalNames([]Wanted{{Export: third}, {Export: second}, {Export: exportA}, {Export: first}, {Export: bootstrapRef}}, newBindingState(nil, "")),
		"whatever the order")

	assert.NotEqual(t, want[second], want[third])
	assert.Len(t, want[second], len("widgets.example.io")+6)
	assert.Empty(t, canonicalNames(nil, newBindingState(nil, "")))
}

func TestSync_SameExportNameOnTwoPaths(t *testing.T) {
	t.Parallel()

	first := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:a"}
	second := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:b"}
	sum := sha256.Sum256([]byte(second.Path))
	secondName := "widgets.example.io-" + hex.EncodeToString(sum[:])[:5]

	p := newPlatform(rule("r", refs(second, first))).addExport(first).addExport(second)
	cl, rec := newClient(t, boundBootstrap())
	e := newEngine(p, true)

	res := mustSync(t, e, cl)
	assert.Equal(t, []string{"create widgets.example.io", "create " + secondName}, rec.take())
	assert.Equal(t, "widgets.example.io", find(t, res, first).Binding)
	assert.Equal(t, secondName, find(t, res, second).Binding)
	assert.Equal(t, first.Path, getBinding(t, cl, "widgets.example.io").Spec.Reference.Export.Path)
	assert.Equal(t, second.Path, getBinding(t, cl, secondName).Spec.Reference.Export.Path)

	bindAll(t, cl, rec)
	res = mustSync(t, e, cl)
	assert.Empty(t, rec.take())
	assert.True(t, res.Settled)
	assert.True(t, res.AllBound)
}

// The name of a binding must not depend on which other exports the workspace
// binds: a rule for a second export of the same name must not take the name
// of a binding that is there.
func TestSync_SecondExportOfTheSameNameIsBound(t *testing.T) {
	t.Parallel()

	first := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:a"}
	second := pmcorev1alpha1.ExportReference{Name: "widgets.example.io", Path: "root:providers:b"}

	for _, normalize := range []bool{false, true} {
		name := "NormalizeNames=false"
		if normalize {
			name = "NormalizeNames=true"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The workspace bound the export of root:providers:b when no rule
			// asked for the one of root:providers:a.
			p := newPlatform(rule("r", refs(second))).addExport(first).addExport(second)
			cl, rec := newClient(t, boundBootstrap())
			e := newEngine(p, normalize)
			mustSync(t, e, cl)
			bindAll(t, cl, rec)
			require.Equal(t, second.Path, getBinding(t, cl, "widgets.example.io").Spec.Reference.Export.Path)

			p.rules = append(p.rules, rule("r2", refs(first)))
			for range 6 {
				mustSync(t, e, cl)
				bindAll(t, cl, rec)
			}
			res := mustSync(t, e, cl)
			assert.Equal(t, phaseBound, find(t, res, first).Phase)
			assert.Equal(t, phaseBound, find(t, res, second).Phase)
			assert.True(t, res.AllBound)
			assert.True(t, res.Settled)
			assert.Len(t, bindingNames(t, cl), 3)
		})
	}
}

func TestSync_BindingOfAnExportOfTheWorkspaceItself(t *testing.T) {
	t.Parallel()

	local := pmcorev1alpha1.ExportReference{Name: "local.example.io", Path: testWorkspace}
	p := newPlatform(rule("r", refs(local))).addExport(local)
	// kcp leaves the path of an export of the workspace itself empty.
	cl, rec := newClient(t, boundBootstrap(),
		binding(local.Name, pmcorev1alpha1.ExportReference{Name: local.Name}, bound()),
		binding("local-stale", pmcorev1alpha1.ExportReference{Name: "gone.example.io"}, managed()),
	)

	res := mustSync(t, newEngine(p, true), cl)
	assert.Equal(t, []string{"patch local-stale", "patch local.example.io"}, rec.take(), "adopted, not created again")
	assert.Equal(t, ManagedBinding{Export: local, Binding: local.Name, Rules: []string{"r"}, Phase: phaseBound}, find(t, res, local))
	assert.True(t, res.Settled)
	assert.Equal(t, []StaleBinding{
		{Export: pmcorev1alpha1.ExportReference{Name: "gone.example.io", Path: testWorkspace}, Binding: "local-stale"},
	}, res.Stale)
	assert.Empty(t, getBinding(t, cl, local.Name).Spec.Reference.Export.Path)
}

func TestSync_Errors(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	t.Run("reading the rules", func(t *testing.T) {
		t.Parallel()
		p := newPlatform()
		p.rulesErr = boom
		cl, rec := newClient(t)

		res, err := syncOnce(t, newEngine(p, true), cl)
		require.ErrorIs(t, err, boom)
		assert.Equal(t, SyncResult{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("listing the bindings", func(t *testing.T) {
		t.Parallel()
		cl, rec := newClient(t)
		rec.listErr = boom

		res, err := syncOnce(t, newEngine(newPlatform(), true), cl)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "listing APIBindings")
		assert.Equal(t, SyncResult{}, res)
		assert.Empty(t, rec.take())
	})

	t.Run("creating one binding does not prevent the others", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA, exportB), required())).addExport(exportA).addExport(exportB)
		cl, rec := newClient(t)
		rec.fail = func(op string, obj ctrlruntimeclient.Object) error {
			if op == "create" && obj.GetName() == exportA.Name {
				return boom
			}
			return nil
		}

		res, err := syncOnce(t, newEngine(p, true), cl)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "APIBinding of root:providers:a:a.example.io: creating APIBinding a.example.io")
		assert.Equal(t, SyncResult{
			Bindings: []ManagedBinding{
				{Export: bootstrapRef, Binding: bootstrapRef.Name, Required: true, Phase: "Pending"},
				{Export: exportA, Rules: []string{"r"}, Required: true, Phase: PhaseMissing},
				{Export: exportB, Binding: exportB.Name, Rules: []string{"r"}, Required: true, Phase: "Pending"},
			},
		}, res)
		assert.Equal(t, []string{exportB.Name, bootstrapRef.Name}, bindingNames(t, cl))
	})

	t.Run("several errors are joined", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA, exportB))).addExport(exportA).addExport(exportB)
		cl, rec := newClient(t, boundBootstrap())
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "create" {
				return boom
			}
			return nil
		}

		res, err := syncOnce(t, newEngine(p, true), cl)
		require.ErrorContains(t, err, "a.example.io")
		require.ErrorContains(t, err, "b.example.io")
		assert.Len(t, res.Bindings, 3)
		assert.False(t, res.Settled)
		assert.True(t, res.RequiredBound)
	})

	t.Run("a binding that exists already is not an error", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
		cl, rec := newClient(t, boundBootstrap())
		// The read was behind: the binding is there.
		rec.fail = func(op string, obj ctrlruntimeclient.Object) error {
			if op == "create" {
				return apierrors.NewAlreadyExists(schema.GroupResource{Group: "apis.kcp.io", Resource: "apibindings"}, obj.GetName())
			}
			return nil
		}

		res := mustSync(t, newEngine(p, true), cl)
		assert.Equal(t, ManagedBinding{Export: exportA, Binding: exportA.Name, Rules: []string{"r"}, Phase: "Pending"}, find(t, res, exportA))
		assert.False(t, res.Settled)
	})

	t.Run("adopting fails", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
		cl, rec := newClient(t, boundBootstrap(), binding(legacyA, exportA, bound()))
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "patch" {
				return boom
			}
			return nil
		}

		res, err := syncOnce(t, newEngine(p, false), cl)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "updating APIBinding "+legacyA)
		assert.Equal(t, ManagedBinding{Export: exportA, Binding: legacyA, Rules: []string{"r"}, Phase: phaseBound}, find(t, res, exportA))
		assert.False(t, res.Settled)
		assert.True(t, res.AllBound)
	})

	t.Run("deleting for a successor fails", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA))).addExport(exportA)
		cl, rec := newClient(t, boundBootstrap(),
			binding(exportA.Name, exportA, managed(), bound()),
			binding(legacyA, exportA, bound()),
		)
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "delete" {
				return boom
			}
			return nil
		}

		res, err := syncOnce(t, newEngine(p, false), cl)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "handing over from APIBinding "+legacyA)
		assert.False(t, res.Settled)
		assert.Equal(t, kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor, getBinding(t, cl, legacyA).Spec.DeletionPolicy)
	})

	t.Run("replacing fails", func(t *testing.T) {
		t.Parallel()
		oldRef := pmcorev1alpha1.ExportReference{Name: "old.example.io", Path: "root:providers:old"}
		p := newPlatform(rule("r", refs(exportA), replaces(oldRef))).addExport(exportA)
		cl, rec := newClient(t, boundBootstrap(),
			binding(exportA.Name, exportA, managed(), bound()),
			binding(oldRef.Name, oldRef, managed(), bound()),
		)
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "patch" {
				return boom
			}
			return nil
		}

		res, err := syncOnce(t, newEngine(p, false), cl)
		require.ErrorIs(t, err, boom)
		require.ErrorContains(t, err, "replacing APIBinding old.example.io of root:providers:old:old.example.io")
		assert.False(t, res.Settled)
		assert.Nil(t, getBinding(t, cl, oldRef.Name).DeletionTimestamp, "not deleted without the deletion policy")
	})
}

// A binding that is bound stays bound when the sync cannot read its export
// or cannot write to it: the result must not say it is missing, or the
// workspace looks unbound on a failed read.
func TestSync_ErrorDoesNotHideABoundBinding(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")

	t.Run("reading the export fails", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA), required())).addExport(exportA)
		p.exportErrs[exportA] = boom
		cl, _ := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, managed(), bound()))

		res, err := syncOnce(t, newEngine(p, true), cl)
		require.ErrorIs(t, err, boom)
		assert.Equal(t, ManagedBinding{Export: exportA, Binding: exportA.Name, Rules: []string{"r"}, Required: true, Phase: phaseBound}, find(t, res, exportA))
		assert.True(t, res.RequiredBound)
		assert.False(t, res.Settled)
	})

	t.Run("updating the binding fails", func(t *testing.T) {
		t.Parallel()
		p := newPlatform(rule("r", refs(exportA), required())).addExport(exportA)
		// Not labelled yet, so the sync has something to write.
		cl, rec := newClient(t, boundBootstrap(), binding(exportA.Name, exportA, bound()))
		rec.fail = func(op string, _ ctrlruntimeclient.Object) error {
			if op == "patch" {
				return boom
			}
			return nil
		}

		res, err := syncOnce(t, newEngine(p, true), cl)
		require.ErrorIs(t, err, boom)
		assert.Equal(t, ManagedBinding{Export: exportA, Binding: exportA.Name, Rules: []string{"r"}, Required: true, Phase: phaseBound}, find(t, res, exportA))
		assert.True(t, res.RequiredBound)
		assert.False(t, res.Settled)
	})
}

func TestPrimary(t *testing.T) {
	t.Parallel()

	now := time.Now()
	assert.Nil(t, primary(nil))

	oldUnbound := binding("a", exportA, createdAt(now.Add(-2*time.Hour)))
	newBound := binding("z", exportA, bound(), createdAt(now))
	olderBound := binding("m", exportA, bound(), createdAt(now.Add(-time.Hour)))
	sameAgeBound := binding("b", exportA, bound(), createdAt(now.Add(-time.Hour)))

	assert.Same(t, oldUnbound, primary([]*kcpapisv1alpha2.APIBinding{oldUnbound}))
	assert.Same(t, newBound, primary([]*kcpapisv1alpha2.APIBinding{oldUnbound, newBound}), "a bound one first")
	assert.Same(t, olderBound, primary([]*kcpapisv1alpha2.APIBinding{newBound, oldUnbound, olderBound}), "then the oldest")
	assert.Same(t, sameAgeBound, primary([]*kcpapisv1alpha2.APIBinding{olderBound, newBound, sameAgeBound}), "then by name")
}

func TestDescribe(t *testing.T) {
	t.Parallel()

	t.Run("bound", func(t *testing.T) {
		t.Parallel()
		b := binding("x", exportA, bound())
		b.Status.Conditions = conditionsv1alpha1.Conditions{{Type: "Stale", Status: corev1.ConditionFalse, Message: "ignored"}}
		mb := ManagedBinding{Phase: PhaseMissing, Message: "before"}
		describe(&mb, b)
		assert.Equal(t, ManagedBinding{Binding: "x", Phase: phaseBound}, mb)
	})

	t.Run("no phase yet", func(t *testing.T) {
		t.Parallel()
		mb := ManagedBinding{Phase: PhaseMissing, Message: "before"}
		describe(&mb, binding("x", exportA))
		assert.Equal(t, ManagedBinding{Binding: "x", Phase: "Pending"}, mb)
	})

	t.Run("binding, with the message of the first failed condition", func(t *testing.T) {
		t.Parallel()
		b := binding("x", exportA)
		b.Status.Phase = kcpapisv1alpha2.APIBindingPhaseBinding
		b.Status.Conditions = conditionsv1alpha1.Conditions{
			{Type: "A", Status: corev1.ConditionTrue, Message: "true"},
			{Type: "B", Status: corev1.ConditionUnknown, Message: "unknown"},
			{Type: "C", Status: corev1.ConditionFalse, Message: "why"},
			{Type: "D", Status: corev1.ConditionFalse, Message: "also"},
		}
		mb := ManagedBinding{}
		describe(&mb, b)
		assert.Equal(t, ManagedBinding{Binding: "x", Phase: "Binding", Message: "why"}, mb)
	})
}
