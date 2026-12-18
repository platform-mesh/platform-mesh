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

package scenarios

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.platform-mesh.io/account-operator/pkg/bindings"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/steps"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// Steps about the APIBindings a workspace of Platform Mesh gets without
// anyone asking.
//
// Which ones that is, the installation says, in one of two ways. A release
// before the APIBindingRules lists them in spec.defaultAPIBindings of the
// WorkspaceTypes (org, account), and kcp binds them when the workspace is
// created, under generated names (core.platform-mesh.io-apyj6). From the
// APIBindingRules on, the rules in root:platform-mesh-system say it: the
// bindings controller of the account-operator creates the bindings, named
// after their APIExport, labels them as managed, annotates them with the
// rules that ask for them and keeps them at what the rules ask for.
//
// The step reads the expectation from whichever of the two the installation
// has, so it holds on the release and on the checkout. On the checkout it
// asks the workspaces the release created for what the rules of the checkout
// ask of them, which the upgrade has to retrofit: the migration step
// bindings-enrolment of the platform-mesh-operator enrols them, and the
// controller renames their bindings without losing an object.

// systemWorkspace is where the APIBindingRules are.
const systemWorkspace = bindings.DefaultSystemWorkspace

// wantedBinding is an APIExport a workspace has to bind.
type wantedBinding struct {
	export pmcorev1alpha1.ExportReference
	// why says who asks for it, for the error.
	why string
	// byRule says that APIBindingRules ask for it: the APIBinding is then
	// managed, and named after the export.
	byRule bool
	// rules are the names of the rules that ask for it, sorted; none for
	// the binding that enrols the workspace.
	rules []string
}

// validateBindings: the workspace at path binds every APIExport the
// installation asks of a workspace of its type, each Bound. Where
// APIBindingRules manage the workspace, also: no APIExport is bound twice,
// no binding is on its way out, and every binding a rule asks for is named
// after its export, managed, and names the rules that ask for it.
func validateBindings(path string) stepFunc {
	return func(ctx context.Context, env Environment) error {
		cl, err := adminClient(ctx, env, path)
		if err != nil {
			return err
		}
		lc := &kcpcorev1alpha1.LogicalCluster{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, lc); err != nil {
			return fmt.Errorf("logical cluster of %s: %w", path, err)
		}
		typePath, ok := lc.Annotations[kcptenancyv1alpha1.LogicalClusterTypeAnnotationKey]
		if !ok {
			return steps.Terminal("workspace %s does not say which type it is of (annotation %s)", path, kcptenancyv1alpha1.LogicalClusterTypeAnnotationKey)
		}
		types, want, err := workspaceTypes(ctx, env, typePath)
		if err != nil {
			return err
		}

		rules, managed, err := bindingRules(ctx, env)
		if err != nil {
			return err
		}
		list := &kcpapisv1alpha2.APIBindingList{}
		if err := cl.List(ctx, list); err != nil {
			return fmt.Errorf("listing APIBindings in %s: %w", path, err)
		}
		if managed {
			// Its labels are what the rules select on. A workspace the
			// release created gets it from the upgrade.
			enrol := enrolment(list.Items)
			if enrol == nil {
				return fmt.Errorf("workspace %s: %w: no APIBinding of %s:%s enrols it", path, wait.ErrNotReady, systemWorkspace, pmcorev1alpha1.BindingsExportName)
			}
			labels := enrol.Labels
			if labels == nil {
				labels = map[string]string{}
			}
			want = append(want, ruleBindings(rules, bindings.Workspace{Path: path, Type: typePath, Types: types, Labels: labels})...)
		}

		if err := checkBindings(want, list.Items, managed); err != nil {
			return fmt.Errorf("workspace %s of type %s: %w", path, typePath, err)
		}
		if managed {
			if err := checkManaged(want, list.Items); err != nil {
				return fmt.Errorf("managed APIBindings of %s: %w", path, err)
			}
		}
		return nil
	}
}

// enrolment returns the APIBinding that enrols a workspace with the bindings
// controller, nil when there is none.
func enrolment(have []kcpapisv1alpha2.APIBinding) *kcpapisv1alpha2.APIBinding {
	for i := range have {
		b := &have[i]
		if ref := b.Spec.Reference.Export; ref != nil && b.DeletionTimestamp == nil && ref.Name == pmcorev1alpha1.BindingsExportName && ref.Path == systemWorkspace {
			return b
		}
	}
	return nil
}

// bindingRules returns the APIBindingRules of the installation, and whether
// it has any: a release before the rules does not serve the API.
func bindingRules(ctx context.Context, env Environment) ([]pmcorev1alpha1.APIBindingRule, bool, error) {
	cl, err := adminClient(ctx, env, systemWorkspace)
	if err != nil {
		return nil, false, err
	}
	rules := &pmcorev1alpha1.APIBindingRuleList{}
	switch err := cl.List(ctx, rules); {
	case meta.IsNoMatchError(err) || apierrors.IsNotFound(err):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("listing APIBindingRules in %s: %w", systemWorkspace, err)
	}
	return rules.Items, true, nil
}

// ruleBindings returns what the rules ask the workspace to bind, the binding
// that enrols it with the controller first.
func ruleBindings(rules []pmcorev1alpha1.APIBindingRule, ws bindings.Workspace) []wantedBinding {
	want := []wantedBinding{{ //nolint:prealloc // grows by what the rules ask for
		export: pmcorev1alpha1.ExportReference{Name: pmcorev1alpha1.BindingsExportName, Path: systemWorkspace},
		why:    "enrols the workspace",
		byRule: true,
	}}
	for _, w := range bindings.Evaluate(rules, ws) {
		want = append(want, wantedBinding{export: w.Export, why: fmt.Sprintf("rules %v", w.Rules), byRule: true, rules: w.Rules})
	}
	return want
}

// workspaceTypes resolves the WorkspaceType at typePath, "<workspace>:<name>"
// as the logical cluster's type annotation has it, to itself and the types
// it extends, transitively, as the rules select on them, and to the exports
// the types bind by default, each with the type that declares it, the
// nearest one when several do. A reference without a path means the
// workspace of the type, as in kcp.
func workspaceTypes(ctx context.Context, env Environment, typePath string) ([]string, []wantedBinding, error) {
	var types []string
	var want []wantedBinding
	seen := map[string]bool{}
	var visit func(typePath string) error
	visit = func(typePath string) error {
		if seen[typePath] {
			return nil
		}
		seen[typePath] = true
		types = append(types, typePath)
		i := strings.LastIndex(typePath, ":")
		if i < 0 {
			return steps.Terminal("workspace type %q is not <workspace>:<name>", typePath)
		}
		wsPath, name := typePath[:i], typePath[i+1:]
		cl, err := adminClient(ctx, env, wsPath)
		if err != nil {
			return err
		}
		wt := &kcptenancyv1alpha1.WorkspaceType{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, wt); err != nil {
			return fmt.Errorf("workspace type %s: %w", typePath, err)
		}
		for _, ref := range wt.Spec.DefaultAPIBindings {
			export := pmcorev1alpha1.ExportReference{Name: ref.Export, Path: ref.Path}
			if export.Path == "" {
				export.Path = wsPath
			}
			if !slices.ContainsFunc(want, func(w wantedBinding) bool { return w.export == export }) {
				want = append(want, wantedBinding{export: export, why: "default of " + typePath})
			}
		}
		for _, ext := range wt.Spec.Extend.With {
			extPath := ext.Path
			if extPath == "" {
				extPath = wsPath
			}
			if err := visit(extPath + ":" + string(ext.Name)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := visit(typePath); err != nil {
		return nil, nil, err
	}
	return types, want, nil
}

// checkBindings compares the APIBindings of a workspace with what it has to
// bind. Something missing or not bound yet is an error wrapping
// wait.ErrNotReady. So are, in a managed workspace, two APIBindings of an
// APIExport a rule asks for and a binding of a rule that is not named after
// its export: the controller replaces a binding under a generated name with
// one named after the export, and nothing in the workspace says when it is
// done. Two APIBindings of an APIExport no rule asks for are terminal:
// nothing is going to fix them.
func checkBindings(want []wantedBinding, have []kcpapisv1alpha2.APIBinding, managed bool) error {
	byExport := map[pmcorev1alpha1.ExportReference][]string{}
	boundBy := map[pmcorev1alpha1.ExportReference]bool{}
	for i := range have {
		b := &have[i]
		if b.Spec.Reference.Export == nil || b.DeletionTimestamp != nil {
			continue
		}
		ref := pmcorev1alpha1.ExportReference{Name: b.Spec.Reference.Export.Name, Path: b.Spec.Reference.Export.Path}
		byExport[ref] = append(byExport[ref], b.Name)
		if b.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
			boundBy[ref] = true
		}
	}

	// Exports of several workspaces that share a name cannot all give it
	// to their binding; the controller appends a hash to all but one.
	sameName := map[string]int{}
	byRule := map[pmcorev1alpha1.ExportReference]bool{}
	for _, w := range want {
		sameName[w.export.Name]++
		byRule[w.export] = byRule[w.export] || w.byRule
	}

	var missing, unbound, twice, renaming, misnamed []string
	for _, w := range want {
		export := fmt.Sprintf("%s:%s (%s)", w.export.Path, w.export.Name, w.why)
		names := byExport[w.export]
		switch {
		case len(names) == 0:
			missing = append(missing, export)
		case !boundBy[w.export]:
			unbound = append(unbound, export)
		case managed && w.byRule && sameName[w.export.Name] == 1 && !slices.Contains(names, w.export.Name):
			misnamed = append(misnamed, fmt.Sprintf("%s is bound by %v", export, names))
		}
	}
	if managed {
		for ref, names := range byExport {
			if len(names) < 2 {
				continue
			}
			slices.Sort(names)
			if byRule[ref] {
				renaming = append(renaming, fmt.Sprintf("%s:%s by %v", ref.Path, ref.Name, names))
			} else {
				twice = append(twice, fmt.Sprintf("%s:%s by %v", ref.Path, ref.Name, names))
			}
		}
		slices.Sort(twice)
		slices.Sort(renaming)
	}

	var errs []error
	if len(twice) != 0 {
		errs = append(errs, steps.Terminal("APIExports bound twice: %v", twice))
	}
	if len(renaming) != 0 {
		errs = append(errs, fmt.Errorf("%w: APIExports of rules bound twice: %v", wait.ErrNotReady, renaming))
	}
	if len(misnamed) != 0 {
		errs = append(errs, fmt.Errorf("%w: APIBindings not named after their APIExport: %v", wait.ErrNotReady, misnamed))
	}
	if len(missing) != 0 || len(unbound) != 0 {
		errs = append(errs, fmt.Errorf("%w: missing %v, not bound %v", wait.ErrNotReady, missing, unbound))
	}
	return errors.Join(errs...)
}

// checkManaged: the APIBindings say what the rules say. A binding a rule
// asks for is managed, names exactly the rules that ask for it, and is not
// marked stale; no binding of such an export is on its way out, as one is
// while a rename is half way; and a managed binding no rule asks for names
// no rule. The controller and this test read the rules the same way.
func checkManaged(want []wantedBinding, have []kcpapisv1alpha2.APIBinding) error {
	asked := map[pmcorev1alpha1.ExportReference]wantedBinding{}
	for _, w := range want {
		if w.byRule {
			asked[w.export] = w
		}
	}
	var problems []string
	for i := range have {
		b := &have[i]
		if b.Spec.Reference.Export == nil {
			continue
		}
		ref := pmcorev1alpha1.ExportReference{Name: b.Spec.Reference.Export.Name, Path: b.Spec.Reference.Export.Path}
		isManaged := b.Labels[pmcorev1alpha1.ManagedBindingLabel] == "true"
		rules, named := b.Annotations[pmcorev1alpha1.BindingRulesAnnotation]
		_, stale := b.Annotations[pmcorev1alpha1.StaleBindingAnnotation]
		w, ok := asked[ref]
		switch {
		case !ok:
			if isManaged && named && b.DeletionTimestamp == nil {
				problems = append(problems, fmt.Sprintf("APIBinding %s of %s:%s names the rules %q, and no rule asks for it", b.Name, ref.Path, ref.Name, rules))
			}
		case b.DeletionTimestamp != nil:
			problems = append(problems, fmt.Sprintf("APIBinding %s of %s:%s (%s) is being deleted", b.Name, ref.Path, ref.Name, w.why))
		case !isManaged:
			problems = append(problems, fmt.Sprintf("APIBinding %s of %s:%s (%s) is not labelled %s", b.Name, ref.Path, ref.Name, w.why, pmcorev1alpha1.ManagedBindingLabel))
		case stale:
			problems = append(problems, fmt.Sprintf("APIBinding %s of %s:%s (%s) is marked stale", b.Name, ref.Path, ref.Name, w.why))
		case rules != strings.Join(w.rules, ",") || named != (len(w.rules) > 0):
			problems = append(problems, fmt.Sprintf("APIBinding %s of %s:%s names the rules %q, want %q", b.Name, ref.Path, ref.Name, rules, strings.Join(w.rules, ",")))
		}
	}
	if len(problems) != 0 {
		slices.Sort(problems)
		// A rule that changed reaches the workspace with the next resync.
		return fmt.Errorf("%w: %v", wait.ErrNotReady, problems)
	}
	return nil
}
