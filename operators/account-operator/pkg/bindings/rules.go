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
	"errors"
	"fmt"
	"slices"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// Workspace is what the rules select on.
type Workspace struct {
	// Path of the workspace, such as root:orgs:acme.
	Path string
	// Type of the workspace, "<path>:<name>".
	Type string
	// Types are Type and every type it extends, transitively, each as
	// "<path>:<name>".
	Types []string
	// Labels of the APIBinding that enrols the workspace. Sync sets them;
	// nil while the workspace has no such binding: a labelSelector then
	// selects nothing.
	Labels map[string]string
}

// Wanted is an APIExport the rules ask a workspace to bind.
type Wanted struct {
	Export pmcorev1alpha1.ExportReference
	// Rules are the names of the rules that ask for it, sorted.
	Rules []string
	// Required says whether one of the rules requires the binding.
	Required bool
	// AcceptAll says whether one of the rules accepts every claim of the
	// export.
	AcceptAll bool
	// Claims are the claims the rules of policy Listed accept.
	Claims []pmcorev1alpha1.PermissionClaim
	// Replaces are the exports whose bindings the binding succeeds.
	Replaces []pmcorev1alpha1.ExportReference
}

// Evaluate returns what the rules ask the workspace to bind, one entry per
// export, sorted by path and name of the export. Invalid rules are left
// out.
func Evaluate(rules []pmcorev1alpha1.APIBindingRule, ws Workspace) []Wanted {
	byExport := map[pmcorev1alpha1.ExportReference]*Wanted{}
	for i := range rules {
		rule := &rules[i]
		if rule.DeletionTimestamp != nil || Validate(rule) != nil || !Matches(rule, ws) {
			continue
		}
		for _, b := range rule.Spec.Bindings {
			w := byExport[b.Export]
			if w == nil {
				w = &Wanted{Export: b.Export}
				byExport[b.Export] = w
			}
			w.Rules = append(w.Rules, rule.Name)
			w.Required = w.Required || rule.Spec.Required
			if b.PermissionClaims.Policy == pmcorev1alpha1.ClaimsPolicyListed {
				w.Claims = append(w.Claims, b.PermissionClaims.Claims...)
			} else {
				w.AcceptAll = true
			}
			for _, r := range b.Replaces {
				if !slices.Contains(w.Replaces, r) {
					w.Replaces = append(w.Replaces, r)
				}
			}
		}
	}

	out := make([]Wanted, 0, len(byExport))
	for _, w := range byExport {
		slices.Sort(w.Rules)
		w.Rules = slices.Compact(w.Rules)
		out = append(out, *w)
	}
	slices.SortFunc(out, func(a, b Wanted) int { return compareExports(a.Export, b.Export) })
	return out
}

func compareExports(a, b pmcorev1alpha1.ExportReference) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Name, b.Name))
}

// Matches reports whether one of the selector terms of the rule selects the
// workspace.
func Matches(rule *pmcorev1alpha1.APIBindingRule, ws Workspace) bool {
	return slices.ContainsFunc(rule.Spec.Selector, func(term pmcorev1alpha1.WorkspaceSelectorTerm) bool {
		return termMatches(term, ws)
	})
}

func termMatches(term pmcorev1alpha1.WorkspaceSelectorTerm, ws Workspace) bool {
	if len(term.WorkspaceTypes) == 0 && len(term.Paths) == 0 && term.LabelSelector == nil {
		return false
	}
	if len(term.WorkspaceTypes) > 0 {
		if !slices.ContainsFunc(term.WorkspaceTypes, func(ref pmcorev1alpha1.WorkspaceTypeReference) bool {
			return slices.Contains(ws.Types, ref.Path+":"+ref.Name)
		}) {
			return false
		}
	}
	if len(term.Paths) > 0 {
		if !slices.ContainsFunc(term.Paths, func(pattern string) bool { return pathMatches(pattern, ws.Path) }) {
			return false
		}
	}
	if term.LabelSelector != nil {
		if ws.Labels == nil {
			return false
		}
		sel, err := metav1.LabelSelectorAsSelector(term.LabelSelector)
		if err != nil || !sel.Matches(labels.Set(ws.Labels)) {
			return false
		}
	}
	return true
}

// pathMatches matches a workspace path with a pattern: "a:b" is that
// workspace, "a:b:*" its direct children and "a:b:**" every workspace below
// it.
func pathMatches(pattern, path string) bool {
	if path == "" {
		return false
	}
	switch {
	case strings.HasSuffix(pattern, ":**"):
		return strings.HasPrefix(path, strings.TrimSuffix(pattern, "**"))
	case strings.HasSuffix(pattern, ":*"):
		rest, ok := strings.CutPrefix(path, strings.TrimSuffix(pattern, "*"))
		return ok && rest != "" && !strings.Contains(rest, ":")
	default:
		return pattern == path
	}
}

// Validate says why the rule cannot be applied, nil if it can.
func Validate(rule *pmcorev1alpha1.APIBindingRule) error {
	var errs []error
	if len(rule.Spec.Selector) == 0 {
		errs = append(errs, errors.New("spec.selector has no terms"))
	}
	for i, term := range rule.Spec.Selector {
		if len(term.WorkspaceTypes) == 0 && len(term.Paths) == 0 && term.LabelSelector == nil {
			errs = append(errs, fmt.Errorf("spec.selector[%d] selects on nothing", i))
		}
		for _, p := range term.Paths {
			if err := validatePathPattern(p); err != nil {
				errs = append(errs, fmt.Errorf("spec.selector[%d].paths: %w", i, err))
			}
		}
		if term.LabelSelector != nil {
			if _, err := metav1.LabelSelectorAsSelector(term.LabelSelector); err != nil {
				errs = append(errs, fmt.Errorf("spec.selector[%d].labelSelector: %w", i, err))
			}
		}
	}
	if len(rule.Spec.Bindings) == 0 {
		errs = append(errs, errors.New("spec.bindings is empty"))
	}
	for i, b := range rule.Spec.Bindings {
		if b.Export.Name == "" || b.Export.Path == "" {
			errs = append(errs, fmt.Errorf("spec.bindings[%d].export needs a name and a path", i))
		}
		if b.Export.Name == pmcorev1alpha1.BindingsExportName {
			errs = append(errs, fmt.Errorf("spec.bindings[%d].export: %s is what enrols a workspace and cannot be bound by a rule", i, pmcorev1alpha1.BindingsExportName))
		}
		if b.PermissionClaims.Policy != pmcorev1alpha1.ClaimsPolicyListed && len(b.PermissionClaims.Claims) > 0 {
			errs = append(errs, fmt.Errorf("spec.bindings[%d].permissionClaims.claims needs policy Listed", i))
		}
		for _, r := range b.Replaces {
			if r == b.Export {
				errs = append(errs, fmt.Errorf("spec.bindings[%d].replaces names the export itself", i))
			}
		}
	}
	return errors.Join(errs...)
}

func validatePathPattern(pattern string) error {
	base := strings.TrimSuffix(strings.TrimSuffix(pattern, ":**"), ":*")
	if base == "" || strings.ContainsAny(base, "* /") {
		return fmt.Errorf("%q is not a workspace path, optionally ending in :* or :**", pattern)
	}
	for _, segment := range strings.Split(base, ":") {
		if segment == "" {
			return fmt.Errorf("%q has an empty path segment", pattern)
		}
	}
	return nil
}
