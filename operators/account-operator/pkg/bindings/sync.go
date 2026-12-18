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
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

const (
	// PhaseMissing is the phase of a wanted binding that does not exist.
	PhaseMissing = "Missing"
	// phasePending is the phase of a binding kcp has not looked at yet.
	phasePending = "Pending"
)

// ManagedBinding is an APIBinding of a workspace that rules ask for.
type ManagedBinding struct {
	// Export is the APIExport to bind.
	Export pmcorev1alpha1.ExportReference
	// Binding is the name of the APIBinding; empty while there is none.
	Binding string
	// Rules are the names of the rules that ask for the binding.
	Rules []string
	// Required says whether one of the rules requires the binding.
	Required bool
	// Phase is the phase of the APIBinding, or PhaseMissing.
	Phase string
	// Message says why the binding is not bound.
	Message string
}

// StaleBinding is a managed APIBinding that no rule asks for any more.
type StaleBinding struct {
	Export  pmcorev1alpha1.ExportReference
	Binding string
}

// Engine makes the APIBindings of a workspace what the rules ask for.
type Engine struct {
	// Platform is where rules, APIExports and WorkspaceTypes are read.
	Platform Platform
	// System is the path of the workspace of the
	// bindings.core.platform-mesh.io APIExport.
	System string
	// NormalizeNames replaces managed APIBindings that are not named after
	// their export, as kcp names the default bindings of a WorkspaceType,
	// with ones that are. kcp hands the objects over before the old binding
	// goes.
	NormalizeNames bool
}

// SyncResult is what a sync found and did.
type SyncResult struct {
	// Bindings are the bindings the rules ask for.
	Bindings []ManagedBinding
	// Stale are managed bindings no rule asks for. They carry the
	// annotation pmcorev1alpha1.StaleBindingAnnotation.
	Stale []StaleBinding
	// RequiredBound says whether every required binding is bound.
	RequiredBound bool
	// AllBound says whether every binding the rules ask for is bound.
	AllBound bool
	// Settled says that the sync left nothing in flight: nothing was
	// created and no binding is being handed over to a successor.
	Settled bool
}

// BootstrapExport returns the APIExport that enrols a workspace.
func (e *Engine) BootstrapExport() pmcorev1alpha1.ExportReference {
	return pmcorev1alpha1.ExportReference{Name: pmcorev1alpha1.BindingsExportName, Path: e.System}
}

// Sync creates, adopts and updates the APIBindings of the workspace behind
// cl so that it binds what the rules ask for, and reports the outcome. It
// reads the bindings through reader, which may be a cache. The labels a
// labelSelector selects on are those of the APIBinding that enrols the
// workspace; Sync ignores ws.Labels. Sync never deletes a binding unless a
// successor takes over its objects: one named after the export
// (NormalizeNames) or the one a rule names (replaces). A managed binding no
// rule asks for is marked stale and left in place.
func (e *Engine) Sync(ctx context.Context, cl ctrlruntimeclient.Client, reader ctrlruntimeclient.Reader, ws Workspace) (SyncResult, error) {
	rules, err := e.Platform.Rules(ctx)
	if err != nil {
		return SyncResult{}, err
	}
	list := &kcpapisv1alpha2.APIBindingList{}
	if err := reader.List(ctx, list); err != nil {
		return SyncResult{}, fmt.Errorf("listing APIBindings: %w", err)
	}
	state := newBindingState(list.Items, ws.Path)
	ws.Labels = nil
	if b := primary(state.live(e.BootstrapExport())); b != nil {
		ws.Labels = b.Labels
		if ws.Labels == nil {
			ws.Labels = map[string]string{}
		}
	}
	// The binding that enrols the workspace comes first: without it the
	// workspace drops out of sight once it is initialized.
	wanted := append([]Wanted{{Export: e.BootstrapExport(), Required: true, AcceptAll: true}}, Evaluate(rules, ws)...)
	names := canonicalNames(wanted, state)
	wantedExports := map[pmcorev1alpha1.ExportReference]bool{}
	for _, w := range wanted {
		wantedExports[w.Export] = true
	}

	res := SyncResult{RequiredBound: true, AllBound: true, Settled: true}
	var errs []error
	replaced := map[pmcorev1alpha1.ExportReference]bool{}
	for _, w := range wanted {
		mb, inFlight, err := e.ensure(ctx, cl, w, names[w.Export], state)
		if err != nil {
			errs = append(errs, fmt.Errorf("APIBinding of %s:%s: %w", w.Export.Path, w.Export.Name, err))
			inFlight = true
		}
		bound := mb.Phase == string(kcpapisv1alpha2.APIBindingPhaseBound)
		res.AllBound = res.AllBound && bound
		if w.Required && !bound {
			res.RequiredBound = false
		}
		res.Settled = res.Settled && !inFlight
		res.Bindings = append(res.Bindings, mb)

		// A successor that is there takes over from what it replaces.
		if mb.Binding == "" {
			continue
		}
		for _, old := range w.Replaces {
			if wantedExports[old] {
				// Another rule still asks for it.
				continue
			}
			replaced[old] = true
			for _, b := range state.live(old) {
				res.Settled = false
				if err := e.handOver(ctx, cl, b); err != nil {
					errs = append(errs, fmt.Errorf("replacing APIBinding %s of %s:%s: %w", b.Name, old.Path, old.Name, err))
				}
			}
			if len(state.deleting(old)) > 0 {
				res.Settled = false
			}
		}
	}

	for ref, bs := range state.byExport {
		if wantedExports[ref] || replaced[ref] {
			continue
		}
		for _, b := range bs {
			if b.Labels[pmcorev1alpha1.ManagedBindingLabel] == "true" && b.DeletionTimestamp == nil {
				res.Stale = append(res.Stale, StaleBinding{Export: ref, Binding: b.Name})
				if err := e.markStale(ctx, cl, b); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	slices.SortFunc(res.Stale, func(a, b StaleBinding) int {
		return cmp.Or(compareExports(a.Export, b.Export), cmp.Compare(a.Binding, b.Binding))
	})

	return res, errors.Join(errs...)
}

// ensure makes the workspace bind the export of w with an APIBinding named
// name, and says whether something is still in flight.
func (e *Engine) ensure(ctx context.Context, cl ctrlruntimeclient.Client, w Wanted, name string, state *bindingState) (ManagedBinding, bool, error) {
	mb := ManagedBinding{Export: w.Export, Rules: w.Rules, Required: w.Required, Phase: PhaseMissing}

	var canonical *kcpapisv1alpha2.APIBinding
	var others []*kcpapisv1alpha2.APIBinding
	for _, b := range state.live(w.Export) {
		if b.Name == name {
			canonical = b
		} else {
			others = append(others, b)
		}
	}
	deleting := state.deleting(w.Export)
	gone := len(deleting) > 0
	// What is there is reported whatever goes wrong below: a failed read or
	// write must not make a bound binding look missing.
	if b := cmp.Or(canonical, primary(others)); b != nil {
		describe(&mb, b)
	}

	export, err := e.Platform.Export(ctx, w.Export)
	if err != nil {
		return mb, false, err
	}

	if export == nil {
		// Nothing to bind and no claims to compare with: report what is
		// there and leave it alone.
		if mb.Binding == "" {
			mb.Message = fmt.Sprintf("APIExport %s:%s does not exist", w.Export.Path, w.Export.Name)
		}
		return mb, false, nil
	}

	switch {
	case canonical == nil && len(others) == 0:
		if gone {
			mb.Message = "an APIBinding of the export is being deleted"
			return mb, true, nil
		}
		if state.byName[name] != nil {
			mb.Message = fmt.Sprintf("the name %s is taken by an APIBinding of another APIExport", name)
			return mb, false, nil
		}
		if err := e.create(ctx, cl, name, w, export, nil); err != nil {
			return mb, false, err
		}
		mb.Binding, mb.Phase = name, phasePending
		return mb, true, nil

	case canonical == nil:
		// Bindings under other names only: the default bindings of a
		// WorkspaceType, or what somebody created by hand.
		old := primary(others)
		taken := state.byName[name]
		if taken != nil && taken.DeletionTimestamp != nil && slices.Contains(deleting, taken) {
			// The binding of that name is this export's and on its way
			// out; its name is free once it is gone.
			return mb, true, e.adopt(ctx, cl, old, w, export)
		}
		if e.NormalizeNames && taken == nil && old.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
			// The successor starts with the claims of the binding it takes
			// over from, so that nothing a user decided is lost.
			if err := e.create(ctx, cl, name, w, export, old.Spec.PermissionClaims); err != nil {
				return mb, false, err
			}
			return mb, true, nil
		}
		if taken != nil && e.NormalizeNames {
			mb.Message = fmt.Sprintf("cannot rename to %s: the name is taken by an APIBinding of another APIExport", name)
		}
		return mb, false, e.adopt(ctx, cl, old, w, export)

	default:
		// Until the binding named after the export has taken over, the
		// one it takes over from serves the APIs: kcp keeps it, also in
		// deletion, until then.
		if canonical.Status.Phase != kcpapisv1alpha2.APIBindingPhaseBound {
			if serving := primary(append(slices.Clone(others), deleting...)); serving != nil && serving.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
				describe(&mb, serving)
			}
		}
		if err := e.adopt(ctx, cl, canonical, w, export); err != nil {
			return mb, false, err
		}
		// Two bindings of one export cannot both bind. The one named after
		// the export stays; kcp hands the objects of the others over to it
		// before it lets them go.
		var errs []error
		for _, b := range others {
			if err := e.handOver(ctx, cl, b); err != nil {
				errs = append(errs, fmt.Errorf("handing over from APIBinding %s: %w", b.Name, err))
			}
		}
		return mb, len(others) > 0 || gone, errors.Join(errs...)
	}
}

// create creates the APIBinding of w, accepting what the rules accept on top
// of the claims in base.
func (e *Engine) create(ctx context.Context, cl ctrlruntimeclient.Client, name string, w Wanted, export *kcpapisv1alpha2.APIExport, base []kcpapisv1alpha2.AcceptablePermissionClaim) error {
	binding := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Labels:      map[string]string{pmcorev1alpha1.ManagedBindingLabel: "true"},
			Annotations: ruleAnnotations(nil, w),
		},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{Name: w.Export.Name, Path: w.Export.Path},
			},
			PermissionClaims: desiredClaims(w, export, base),
		},
	}
	if err := cl.Create(ctx, binding); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// A read that was behind; the next sync sees it.
			return nil
		}
		return fmt.Errorf("creating APIBinding %s: %w", name, err)
	}
	log.FromContext(ctx).Info("Created APIBinding", "name", name, "exportPath", w.Export.Path, "export", w.Export.Name, "rules", w.Rules)
	return nil
}

// adopt marks the APIBinding as managed, names the rules that ask for it and
// makes it accept the claims the rules accept. It writes only when something
// differs: every write to an APIBinding wakes whoever watches it.
func (e *Engine) adopt(ctx context.Context, cl ctrlruntimeclient.Client, binding *kcpapisv1alpha2.APIBinding, w Wanted, export *kcpapisv1alpha2.APIExport) error {
	updated := binding.DeepCopy()
	changed := false
	if updated.Labels[pmcorev1alpha1.ManagedBindingLabel] != "true" {
		if updated.Labels == nil {
			updated.Labels = map[string]string{}
		}
		updated.Labels[pmcorev1alpha1.ManagedBindingLabel] = "true"
		changed = true
	}
	if annotations := ruleAnnotations(binding.Annotations, w); !maps.Equal(annotations, binding.Annotations) {
		updated.Annotations = annotations
		changed = true
	}
	if claims := desiredClaims(w, export, binding.Spec.PermissionClaims); !claimsEqual(claims, binding.Spec.PermissionClaims) {
		updated.Spec.PermissionClaims = claims
		changed = true
	}
	if !changed {
		return nil
	}
	if err := cl.Patch(ctx, updated, ctrlruntimeclient.MergeFrom(binding)); err != nil {
		return fmt.Errorf("updating APIBinding %s: %w", binding.Name, err)
	}
	log.FromContext(ctx).Info("Updated APIBinding", "name", binding.Name, "exportPath", w.Export.Path, "export", w.Export.Name)
	return nil
}

// ruleAnnotations returns the annotations of an APIBinding the rules of w ask
// for: those in base, with the names of the rules and without the stale
// mark. Nil when there are none.
func ruleAnnotations(base map[string]string, w Wanted) map[string]string {
	out := maps.Clone(base)
	delete(out, pmcorev1alpha1.StaleBindingAnnotation)
	delete(out, pmcorev1alpha1.BindingRulesAnnotation)
	if len(w.Rules) > 0 {
		if out == nil {
			out = map[string]string{}
		}
		out[pmcorev1alpha1.BindingRulesAnnotation] = strings.Join(w.Rules, ",")
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// markStale marks a managed APIBinding no rule asks for any more.
func (e *Engine) markStale(ctx context.Context, cl ctrlruntimeclient.Client, binding *kcpapisv1alpha2.APIBinding) error {
	_, named := binding.Annotations[pmcorev1alpha1.BindingRulesAnnotation]
	if binding.Annotations[pmcorev1alpha1.StaleBindingAnnotation] == "true" && !named {
		return nil
	}
	updated := binding.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	updated.Annotations[pmcorev1alpha1.StaleBindingAnnotation] = "true"
	delete(updated.Annotations, pmcorev1alpha1.BindingRulesAnnotation)
	if err := cl.Patch(ctx, updated, ctrlruntimeclient.MergeFrom(binding)); err != nil {
		return fmt.Errorf("marking APIBinding %s stale: %w", binding.Name, err)
	}
	log.FromContext(ctx).Info("Marked APIBinding stale, no rule asks for it", "name", binding.Name)
	return nil
}

// handOver deletes an APIBinding whose objects a successor takes over. With
// deletionPolicy WaitForSuccessor kcp keeps the binding, and with it its
// objects, until another binding serves the same resources with the same
// schema and identity.
func (e *Engine) handOver(ctx context.Context, cl ctrlruntimeclient.Client, binding *kcpapisv1alpha2.APIBinding) error {
	if binding.Spec.DeletionPolicy != kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor {
		updated := binding.DeepCopy()
		updated.Spec.DeletionPolicy = kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor
		if err := cl.Patch(ctx, updated, ctrlruntimeclient.MergeFrom(binding)); err != nil {
			return fmt.Errorf("setting deletionPolicy WaitForSuccessor: %w", err)
		}
		// A kcp that does not know the field drops it, and deleting the
		// binding would then delete every object of its APIs.
		if updated.Spec.DeletionPolicy != kcpapisv1alpha2.APIBindingDeletionPolicyWaitForSuccessor {
			return errors.New("kcp did not keep deletionPolicy WaitForSuccessor, not deleting the APIBinding")
		}
		binding = updated
	}
	if err := cl.Delete(ctx, binding); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting: %w", err)
	}
	log.FromContext(ctx).Info("Deleted APIBinding for its successor to take over", "name", binding.Name)
	return nil
}

// describe fills in what the status says about an APIBinding.
func describe(mb *ManagedBinding, b *kcpapisv1alpha2.APIBinding) {
	mb.Binding = b.Name
	mb.Phase = cmp.Or(string(b.Status.Phase), phasePending)
	mb.Message = ""
	if b.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
		return
	}
	for _, c := range b.Status.Conditions {
		if c.Status == corev1.ConditionFalse && c.Message != "" {
			mb.Message = c.Message
			return
		}
	}
}

// primary returns the binding to keep of several of one export: a bound one
// before the others, then the oldest.
func primary(bs []*kcpapisv1alpha2.APIBinding) *kcpapisv1alpha2.APIBinding {
	if len(bs) == 0 {
		return nil
	}
	return slices.MinFunc(bs, func(a, b *kcpapisv1alpha2.APIBinding) int {
		return cmp.Or(
			cmp.Compare(boundRank(a), boundRank(b)),
			a.CreationTimestamp.Compare(b.CreationTimestamp.Time),
			cmp.Compare(a.Name, b.Name),
		)
	})
}

func boundRank(b *kcpapisv1alpha2.APIBinding) int {
	if b.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
		return 0
	}
	return 1
}

// bindingState is the APIBindings of a workspace by what they bind.
type bindingState struct {
	byExport map[pmcorev1alpha1.ExportReference][]*kcpapisv1alpha2.APIBinding
	byName   map[string]*kcpapisv1alpha2.APIBinding
}

func newBindingState(items []kcpapisv1alpha2.APIBinding, workspacePath string) *bindingState {
	s := &bindingState{
		byExport: map[pmcorev1alpha1.ExportReference][]*kcpapisv1alpha2.APIBinding{},
		byName:   map[string]*kcpapisv1alpha2.APIBinding{},
	}
	for i := range items {
		b := &items[i]
		s.byName[b.Name] = b
		if b.Spec.Reference.Export == nil {
			continue
		}
		ref := pmcorev1alpha1.ExportReference{Name: b.Spec.Reference.Export.Name, Path: b.Spec.Reference.Export.Path}
		if ref.Path == "" {
			// An export of the workspace itself.
			ref.Path = workspacePath
		}
		s.byExport[ref] = append(s.byExport[ref], b)
	}
	return s
}

// live returns the bindings of the export that are not being deleted,
// sorted by name.
func (s *bindingState) live(ref pmcorev1alpha1.ExportReference) []*kcpapisv1alpha2.APIBinding {
	return s.filter(ref, false)
}

// deleting returns the bindings of the export that are being deleted.
func (s *bindingState) deleting(ref pmcorev1alpha1.ExportReference) []*kcpapisv1alpha2.APIBinding {
	return s.filter(ref, true)
}

func (s *bindingState) filter(ref pmcorev1alpha1.ExportReference, deleting bool) []*kcpapisv1alpha2.APIBinding {
	var out []*kcpapisv1alpha2.APIBinding
	for _, b := range s.byExport[ref] {
		if (b.DeletionTimestamp != nil) == deleting {
			out = append(out, b)
		}
	}
	slices.SortFunc(out, func(a, b *kcpapisv1alpha2.APIBinding) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// canonicalNames returns the name of the APIBinding of every wanted export:
// the name of the export. When exports of several workspaces share a name,
// one keeps it and the others get a hash of their path appended. The one
// that keeps it is the export a binding of that name binds already, so that
// a rule for a second export never renames an established binding;
// otherwise the first by path.
func canonicalNames(wanted []Wanted, state *bindingState) map[pmcorev1alpha1.ExportReference]string {
	byName := map[string][]pmcorev1alpha1.ExportReference{}
	for _, w := range wanted {
		byName[w.Export.Name] = append(byName[w.Export.Name], w.Export)
	}
	names := map[pmcorev1alpha1.ExportReference]string{}
	for name, refs := range byName {
		slices.SortFunc(refs, compareExports)
		owner := refs[0]
		if b := state.byName[name]; b != nil && len(refs) > 1 {
			for _, ref := range refs {
				if slices.Contains(state.byExport[ref], b) {
					owner = ref
				}
			}
		}
		for _, ref := range refs {
			if ref == owner {
				names[ref] = name
				continue
			}
			sum := sha256.Sum256([]byte(ref.Path))
			names[ref] = name + "-" + hex.EncodeToString(sum[:])[:5]
		}
	}
	return names
}
