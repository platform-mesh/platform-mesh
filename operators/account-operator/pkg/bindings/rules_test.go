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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPathMatches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		pattern, path string
		want          bool
	}{
		{"root:orgs", "root:orgs", true},
		{"root:orgs", "root:orgs:acme", false},
		{"root:orgs", "root", false},
		{"root:orgs", "root:orgsx", false},
		{"root:orgs", "", false},
		{"", "", false},

		{"root:orgs:*", "root:orgs:acme", true},
		{"root:orgs:*", "root:orgs:acme:team", false},
		{"root:orgs:*", "root:orgs", false},
		{"root:orgs:*", "root:orgs:", false},
		{"root:orgs:*", "root:orgsx:acme", false},
		{"root:orgs:*", "root", false},
		{"root:orgs:*", "", false},

		{"root:orgs:**", "root:orgs:acme", true},
		{"root:orgs:**", "root:orgs:acme:team", true},
		{"root:orgs:**", "root:orgs:acme:team:deep", true},
		{"root:orgs:**", "root:orgs", false},
		{"root:orgs:**", "root:orgsx:acme", false},
		{"root:orgs:**", "root:providers:x", false},
		{"root:orgs:**", "", false},
		{"root:**", "root:orgs", true},
		{"root:**", "root", false},
	}
	for _, tt := range tests {
		t.Run(tt.pattern+" on "+tt.path, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, pathMatches(tt.pattern, tt.path))
		})
	}
}

func TestMatches(t *testing.T) {
	t.Parallel()

	orgType := pmcorev1alpha1.WorkspaceTypeReference{Name: "org", Path: "root"}
	accountType := pmcorev1alpha1.WorkspaceTypeReference{Name: "account", Path: "root"}
	baseType := pmcorev1alpha1.WorkspaceTypeReference{Name: "bindings", Path: "root"}
	teamLabels := &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "gold"}}

	ws := Workspace{
		Path:   "root:orgs:acme",
		Type:   "root:org",
		Types:  []string{"root:org", "root:bindings"},
		Labels: map[string]string{"tier": "gold"},
	}

	tests := []struct {
		name  string
		terms []pmcorev1alpha1.WorkspaceSelectorTerm
		ws    Workspace
		want  bool
	}{
		{name: "no terms", ws: ws, want: false},
		{name: "empty term matches nothing", terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{}}, ws: ws, want: false},
		{
			name:  "type",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{orgType}}},
			ws:    ws, want: true,
		},
		{
			name:  "one of several types",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{accountType, orgType}}},
			ws:    ws, want: true,
		},
		{
			name:  "type it extends, transitively",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{baseType}}},
			ws:    ws, want: true,
		},
		{
			name:  "other type",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{accountType}}},
			ws:    ws, want: false,
		},
		{
			name:  "same type name in another workspace",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{{Name: "org", Path: "root:other"}}}},
			ws:    ws, want: false,
		},
		{
			name:  "type is not read from Type but from Types",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{orgType}}},
			ws:    Workspace{Path: "root:orgs:acme", Type: "root:org"}, want: false,
		},
		{
			name:  "path",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{Paths: []string{"root:providers:*", "root:orgs:*"}}},
			ws:    ws, want: true,
		},
		{
			name:  "other path",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{Paths: []string{"root:providers:*"}}},
			ws:    ws, want: false,
		},
		{
			name:  "labels",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{LabelSelector: teamLabels}},
			ws:    ws, want: true,
		},
		{
			name:  "other labels",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "silver"}}}},
			ws:    ws, want: false,
		},
		{
			name: "invalid labelSelector matches nothing",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{LabelSelector: &metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "tier", Operator: "Sometimes"}},
			}}},
			ws: ws, want: false,
		},
		{
			name:  "labelSelector on a workspace that is not enrolled",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{LabelSelector: &metav1.LabelSelector{}}},
			ws:    Workspace{Path: "root:orgs:acme"}, want: false,
		},
		{
			name:  "empty labelSelector on an enrolled workspace without labels",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{LabelSelector: &metav1.LabelSelector{}}},
			ws:    Workspace{Path: "root:orgs:acme", Labels: map[string]string{}}, want: true,
		},
		{
			name: "all fields of a term have to match",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{
				WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{orgType},
				Paths:          []string{"root:orgs:*"},
				LabelSelector:  teamLabels,
			}},
			ws: ws, want: true,
		},
		{
			name: "AND: type differs",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{
				WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{accountType},
				Paths:          []string{"root:orgs:*"},
				LabelSelector:  teamLabels,
			}},
			ws: ws, want: false,
		},
		{
			name: "AND: path differs",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{
				WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{orgType},
				Paths:          []string{"root:providers:*"},
				LabelSelector:  teamLabels,
			}},
			ws: ws, want: false,
		},
		{
			name: "AND: labels differ",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{{
				WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{orgType},
				Paths:          []string{"root:orgs:*"},
				LabelSelector:  &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "silver"}},
			}},
			ws: ws, want: false,
		},
		{
			name: "OR: second term matches",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{
				{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{accountType}},
				{},
				{Paths: []string{"root:orgs:acme"}},
			},
			ws: ws, want: true,
		},
		{
			name: "OR: no term matches",
			terms: []pmcorev1alpha1.WorkspaceSelectorTerm{
				{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{accountType}},
				{Paths: []string{"root:providers:**"}},
			},
			ws: ws, want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := &pmcorev1alpha1.APIBindingRule{Spec: pmcorev1alpha1.APIBindingRuleSpec{Selector: tt.terms}}
			assert.Equal(t, tt.want, Matches(r, tt.ws))
		})
	}
}

func TestEvaluate(t *testing.T) {
	t.Parallel()

	old1 := pmcorev1alpha1.ExportReference{Name: "old1.example.io", Path: "root:old"}
	old2 := pmcorev1alpha1.ExportReference{Name: "old2.example.io", Path: "root:old"}
	configmaps := pmcorev1alpha1.PermissionClaim{Resource: "configmaps"}
	secrets := pmcorev1alpha1.PermissionClaim{Resource: "secrets", Verbs: []string{"get"}}

	t.Run("nothing", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, Evaluate(nil, testWS()))
	})

	t.Run("merges the rules of one export", func(t *testing.T) {
		t.Parallel()
		rules := []pmcorev1alpha1.APIBindingRule{
			rule("z-listed", refs(exportA), listed(configmaps), replaces(old1)),
			rule("m-required", refs(exportA), listed(secrets), required(), replaces(old2, old1)),
			rule("a-listed", refs(exportA), listed(configmaps)),
		}
		got := Evaluate(rules, testWS())
		require.Len(t, got, 1)
		assert.Equal(t, Wanted{
			Export:    exportA,
			Rules:     []string{"a-listed", "m-required", "z-listed"},
			Required:  true,
			AcceptAll: false,
			Claims:    []pmcorev1alpha1.PermissionClaim{configmaps, secrets, configmaps},
			Replaces:  []pmcorev1alpha1.ExportReference{old1, old2},
		}, got[0])
	})

	t.Run("AcceptAll wins over Listed, in either order", func(t *testing.T) {
		t.Parallel()
		all := rule("all", refs(exportA))
		some := rule("some", refs(exportA), listed(configmaps))
		for _, rules := range [][]pmcorev1alpha1.APIBindingRule{{all, some}, {some, all}} {
			got := Evaluate(rules, testWS())
			require.Len(t, got, 1)
			assert.True(t, got[0].AcceptAll)
			assert.False(t, got[0].Required)
			assert.Equal(t, []pmcorev1alpha1.PermissionClaim{configmaps}, got[0].Claims)
			assert.Equal(t, []string{"all", "some"}, got[0].Rules)
		}
	})

	t.Run("explicit policy AcceptAll", func(t *testing.T) {
		t.Parallel()
		r := rule("all", refs(exportA))
		r.Spec.Bindings[0].PermissionClaims.Policy = pmcorev1alpha1.ClaimsPolicyAcceptAll
		got := Evaluate([]pmcorev1alpha1.APIBindingRule{r}, testWS())
		require.Len(t, got, 1)
		assert.True(t, got[0].AcceptAll)
	})

	t.Run("a rule naming an export twice counts once", func(t *testing.T) {
		t.Parallel()
		got := Evaluate([]pmcorev1alpha1.APIBindingRule{rule("twice", refs(exportA, exportA))}, testWS())
		require.Len(t, got, 1)
		assert.Equal(t, []string{"twice"}, got[0].Rules)
	})

	t.Run("required of one export does not leak to another", func(t *testing.T) {
		t.Parallel()
		got := Evaluate([]pmcorev1alpha1.APIBindingRule{
			rule("a", refs(exportA), required()),
			rule("b", refs(exportB)),
		}, testWS())
		require.Len(t, got, 2)
		assert.True(t, got[0].Required)
		assert.False(t, got[1].Required)
	})

	t.Run("sorted by path, then name", func(t *testing.T) {
		t.Parallel()
		e1 := pmcorev1alpha1.ExportReference{Name: "z", Path: "root:a"}
		e2 := pmcorev1alpha1.ExportReference{Name: "a", Path: "root:b"}
		e3 := pmcorev1alpha1.ExportReference{Name: "b", Path: "root:b"}
		e4 := pmcorev1alpha1.ExportReference{Name: "a", Path: "root:c"}
		got := Evaluate([]pmcorev1alpha1.APIBindingRule{
			rule("r1", refs(e4, e3)),
			rule("r2", refs(e2, e1)),
		}, testWS())
		exports := make([]pmcorev1alpha1.ExportReference, 0, len(got))
		for _, w := range got {
			exports = append(exports, w.Export)
		}
		assert.Equal(t, refs(e1, e2, e3, e4), exports)
	})

	t.Run("skips rules that do not match, are invalid or are being deleted", func(t *testing.T) {
		t.Parallel()
		now := metav1.Now()
		deleted := rule("deleted", refs(exportA))
		deleted.DeletionTimestamp = &now
		invalid := rule("invalid", refs(exportA, pmcorev1alpha1.ExportReference{Name: "no-path"}))
		elsewhere := rule("elsewhere", refs(exportA), selecting(pmcorev1alpha1.WorkspaceSelectorTerm{Paths: []string{"root:providers:*"}}))
		bootstrap := rule("bootstrap", refs(exportA, bootstrapRef))

		assert.Empty(t, Evaluate([]pmcorev1alpha1.APIBindingRule{deleted, invalid, elsewhere, bootstrap}, testWS()))

		got := Evaluate([]pmcorev1alpha1.APIBindingRule{deleted, invalid, elsewhere, bootstrap, rule("good", refs(exportB))}, testWS())
		require.Len(t, got, 1)
		assert.Equal(t, exportB, got[0].Export)
		assert.Equal(t, []string{"good"}, got[0].Rules)
	})

	t.Run("does not change the rules", func(t *testing.T) {
		t.Parallel()
		rules := []pmcorev1alpha1.APIBindingRule{rule("r", refs(exportA), listed(configmaps), replaces(old1))}
		before := rules[0].DeepCopy()
		got := Evaluate(rules, testWS())
		require.Len(t, got, 1)
		got[0].Claims[0].Resource = "changed"
		assert.Equal(t, before.Spec.Selector, rules[0].Spec.Selector)
		assert.Equal(t, before.Spec.Bindings[0].Replaces, rules[0].Spec.Bindings[0].Replaces)
	})
}

func TestValidate(t *testing.T) {
	t.Parallel()

	valid := func() *pmcorev1alpha1.APIBindingRule {
		r := rule("r", refs(exportA))
		return &r
	}

	tests := []struct {
		name    string
		mutate  func(r *pmcorev1alpha1.APIBindingRule)
		wantErr []string
	}{
		{name: "valid", mutate: func(*pmcorev1alpha1.APIBindingRule) {}},
		{
			name: "valid with every kind of selector, Listed claims and replaces",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Selector = []pmcorev1alpha1.WorkspaceSelectorTerm{
					{WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{{Name: "org", Path: "root"}}},
					{Paths: []string{"root", "root:orgs", "root:orgs:*", "root:orgs:**"}},
					{LabelSelector: &metav1.LabelSelector{}},
				}
				r.Spec.Bindings[0].PermissionClaims = pmcorev1alpha1.ClaimsAcceptance{
					Policy: pmcorev1alpha1.ClaimsPolicyListed,
					Claims: []pmcorev1alpha1.PermissionClaim{{Resource: "configmaps"}},
				}
				r.Spec.Bindings[0].Replaces = refs(exportB)
			},
		},
		{
			name:    "no selector terms",
			mutate:  func(r *pmcorev1alpha1.APIBindingRule) { r.Spec.Selector = nil },
			wantErr: []string{"spec.selector has no terms"},
		},
		{
			name: "term selects on nothing",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Selector = append(r.Spec.Selector, pmcorev1alpha1.WorkspaceSelectorTerm{})
			},
			wantErr: []string{"spec.selector[1] selects on nothing"},
		},
		{
			name: "invalid labelSelector",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Selector[0].LabelSelector = &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "tier", Operator: "Sometimes"}},
				}
			},
			wantErr: []string{"spec.selector[0].labelSelector"},
		},
		{
			name:    "no bindings",
			mutate:  func(r *pmcorev1alpha1.APIBindingRule) { r.Spec.Bindings = nil },
			wantErr: []string{"spec.bindings is empty"},
		},
		{
			name:    "export without a name",
			mutate:  func(r *pmcorev1alpha1.APIBindingRule) { r.Spec.Bindings[0].Export.Name = "" },
			wantErr: []string{"spec.bindings[0].export needs a name and a path"},
		},
		{
			name:    "export without a path",
			mutate:  func(r *pmcorev1alpha1.APIBindingRule) { r.Spec.Bindings[0].Export.Path = "" },
			wantErr: []string{"spec.bindings[0].export needs a name and a path"},
		},
		{
			name: "binds the bootstrap export",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Bindings = append(r.Spec.Bindings, pmcorev1alpha1.RuleBinding{Export: bootstrapRef})
			},
			wantErr: []string{"spec.bindings[1].export: bindings.core.platform-mesh.io is what enrols a workspace"},
		},
		{
			name: "binds the bootstrap export of another workspace",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Bindings[0].Export = pmcorev1alpha1.ExportReference{Name: pmcorev1alpha1.BindingsExportName, Path: "root:elsewhere"}
			},
			wantErr: []string{"spec.bindings[0].export: bindings.core.platform-mesh.io"},
		},
		{
			name: "claims with the default policy",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Bindings[0].PermissionClaims.Claims = []pmcorev1alpha1.PermissionClaim{{Resource: "configmaps"}}
			},
			wantErr: []string{"spec.bindings[0].permissionClaims.claims needs policy Listed"},
		},
		{
			name: "claims with policy AcceptAll",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Bindings[0].PermissionClaims = pmcorev1alpha1.ClaimsAcceptance{
					Policy: pmcorev1alpha1.ClaimsPolicyAcceptAll,
					Claims: []pmcorev1alpha1.PermissionClaim{{Resource: "configmaps"}},
				}
			},
			wantErr: []string{"spec.bindings[0].permissionClaims.claims needs policy Listed"},
		},
		{
			name: "replaces itself",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Bindings[0].Replaces = refs(exportB, exportA)
			},
			wantErr: []string{"spec.bindings[0].replaces names the export itself"},
		},
		{
			name: "several errors are all reported",
			mutate: func(r *pmcorev1alpha1.APIBindingRule) {
				r.Spec.Selector = nil
				r.Spec.Bindings = nil
			},
			wantErr: []string{"spec.selector has no terms", "spec.bindings is empty"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := valid()
			tt.mutate(r)
			err := Validate(r)
			if len(tt.wantErr) == 0 {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, want := range tt.wantErr {
				assert.ErrorContains(t, err, want)
			}
		})
	}
}

func TestValidate_PathPatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		pattern string
		wantErr string
	}{
		{pattern: "root"},
		{pattern: "root:orgs"},
		{pattern: "root:orgs:*"},
		{pattern: "root:orgs:**"},
		{pattern: "root:*"},
		{pattern: "root:**"},

		{pattern: "", wantErr: "is not a workspace path"},
		{pattern: "*", wantErr: "is not a workspace path"},
		{pattern: "**", wantErr: "is not a workspace path"},
		{pattern: ":*", wantErr: "is not a workspace path"},
		{pattern: ":**", wantErr: "is not a workspace path"},
		{pattern: "root:*:team", wantErr: "is not a workspace path"},
		{pattern: "root:**:team", wantErr: "is not a workspace path"},
		{pattern: "root:org*", wantErr: "is not a workspace path"},
		{pattern: "root:***", wantErr: "is not a workspace path"},
		{pattern: "root:*:*", wantErr: "is not a workspace path"},
		{pattern: "root orgs", wantErr: "is not a workspace path"},
		{pattern: "root/orgs", wantErr: "is not a workspace path"},
		{pattern: "root::orgs", wantErr: "has an empty path segment"},
		{pattern: ":root", wantErr: "has an empty path segment"},
		{pattern: "root:", wantErr: "has an empty path segment"},
		{pattern: "root::*", wantErr: "has an empty path segment"},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			t.Parallel()
			r := rule("r", refs(exportA), selecting(pmcorev1alpha1.WorkspaceSelectorTerm{Paths: []string{tt.pattern}}))
			err := Validate(&r)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.ErrorContains(t, err, "spec.selector[0].paths")
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
