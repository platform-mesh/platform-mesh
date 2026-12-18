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

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

func exportWith(claims ...kcpapisv1alpha2.PermissionClaim) *kcpapisv1alpha2.APIExport {
	return &kcpapisv1alpha2.APIExport{Spec: kcpapisv1alpha2.APIExportSpec{PermissionClaims: claims}}
}

func TestDesiredClaims_AcceptAll(t *testing.T) {
	t.Parallel()

	scoped := exportClaim("", "secrets", "", "get")
	scoped.DefaultSelector = &kcpapisv1alpha2.PermissionClaimSelector{
		LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "x"}},
	}
	export := exportWith(
		exportClaim("", "configmaps", "", "get", "list"),
		scoped,
		exportClaim("example.io", "widgets", "hash1", "*"),
	)

	t.Run("accepts every claim of the export with its verbs", func(t *testing.T) {
		t.Parallel()
		got := desiredClaims(Wanted{AcceptAll: true}, export, nil)
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
			accepted("", "configmaps", "", "get", "list"),
			withLabelSelector(accepted("", "secrets", "", "get"), map[string]string{"app": "x"}),
			accepted("example.io", "widgets", "hash1", "*"),
		}, got)
	})

	t.Run("does not share memory with the export", func(t *testing.T) {
		t.Parallel()
		export := export.DeepCopy()
		got := desiredClaims(Wanted{AcceptAll: true}, export, nil)
		got[0].Verbs[0] = "changed"
		got[1].Selector.MatchLabels["app"] = "changed"
		assert.Equal(t, []string{"get", "list"}, export.Spec.PermissionClaims[0].Verbs)
		assert.Equal(t, "x", export.Spec.PermissionClaims[1].DefaultSelector.MatchLabels["app"])
	})

	t.Run("an existing claim keeps its selector and is accepted", func(t *testing.T) {
		t.Parallel()
		existing := []kcpapisv1alpha2.AcceptablePermissionClaim{
			withLabelSelector(rejected("", "configmaps", "", "get"), map[string]string{"mine": "yes"}),
			// The default selector of the export does not replace the one
			// that is there: it is immutable.
			accepted("", "secrets", "", "get"),
		}
		before := []kcpapisv1alpha2.AcceptablePermissionClaim{*existing[0].DeepCopy(), *existing[1].DeepCopy()}

		got := desiredClaims(Wanted{AcceptAll: true}, export, existing)
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
			withLabelSelector(accepted("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
			accepted("", "secrets", "", "get"),
			accepted("example.io", "widgets", "hash1", "*"),
		}, got)
		assert.Equal(t, before, existing, "the existing claims are not changed in place")
	})

	t.Run("claims of another identity are different claims", func(t *testing.T) {
		t.Parallel()
		existing := []kcpapisv1alpha2.AcceptablePermissionClaim{rejected("example.io", "widgets", "hash0", "*")}
		got := desiredClaims(Wanted{AcceptAll: true}, exportWith(exportClaim("example.io", "widgets", "hash1", "*")), existing)
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
			rejected("example.io", "widgets", "hash0", "*"),
			accepted("example.io", "widgets", "hash1", "*"),
		}, got)
	})

	t.Run("claims the export does not have are preserved untouched", func(t *testing.T) {
		t.Parallel()
		existing := []kcpapisv1alpha2.AcceptablePermissionClaim{
			rejected("", "pods", "", "get"),
			withLabelSelector(accepted("", "services", "", "list"), map[string]string{"a": "b"}),
		}
		got := desiredClaims(Wanted{AcceptAll: true}, exportWith(exportClaim("", "configmaps", "", "get")), existing)
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{
			rejected("", "pods", "", "get"),
			withLabelSelector(accepted("", "services", "", "list"), map[string]string{"a": "b"}),
			accepted("", "configmaps", "", "get"),
		}, got)
	})

	t.Run("an export without claims", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, desiredClaims(Wanted{AcceptAll: true}, exportWith(), nil))
	})
}

func TestDesiredClaims_Listed(t *testing.T) {
	t.Parallel()

	export := exportWith(
		exportClaim("", "configmaps", "", "get", "list"),
		exportClaim("", "secrets", "", "get", "list", "watch"),
		exportClaim("example.io", "widgets", "hash1", "get"),
		exportClaim("example.io", "widgets", "hash2", "list"),
		exportClaim("example.io", "gadgets", "hash1", "get"),
	)

	tests := []struct {
		name     string
		claims   []pmcorev1alpha1.PermissionClaim
		existing []kcpapisv1alpha2.AcceptablePermissionClaim
		want     []kcpapisv1alpha2.AcceptablePermissionClaim
	}{
		{
			name: "nothing listed accepts nothing",
			want: []kcpapisv1alpha2.AcceptablePermissionClaim{},
		},
		{
			name:   "only the listed claim, with the verbs of the export",
			claims: []pmcorev1alpha1.PermissionClaim{{Resource: "configmaps"}},
			want:   []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("", "configmaps", "", "get", "list")},
		},
		{
			name:   "the verbs of the rule when it gives some",
			claims: []pmcorev1alpha1.PermissionClaim{{Resource: "secrets", Verbs: []string{"get"}}},
			want:   []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("", "secrets", "", "get")},
		},
		{
			name:   "a listed claim the export does not have is left out",
			claims: []pmcorev1alpha1.PermissionClaim{{Resource: "pods"}, {Group: "other.io", Resource: "configmaps"}, {Resource: "configmaps"}},
			want:   []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("", "configmaps", "", "get", "list")},
		},
		{
			name:   "without an identity every identity of the export is accepted",
			claims: []pmcorev1alpha1.PermissionClaim{{Group: "example.io", Resource: "widgets"}},
			want: []kcpapisv1alpha2.AcceptablePermissionClaim{
				accepted("example.io", "widgets", "hash1", "get"),
				accepted("example.io", "widgets", "hash2", "list"),
			},
		},
		{
			name:   "with an identity only that one",
			claims: []pmcorev1alpha1.PermissionClaim{{Group: "example.io", Resource: "widgets", IdentityHash: "hash2"}},
			want:   []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("example.io", "widgets", "hash2", "list")},
		},
		{
			name:   "with an identity the export does not have",
			claims: []pmcorev1alpha1.PermissionClaim{{Group: "example.io", Resource: "widgets", IdentityHash: "hash3"}},
			want:   []kcpapisv1alpha2.AcceptablePermissionClaim{},
		},
		{
			name:   "an existing rejected claim that is listed is accepted and keeps its selector",
			claims: []pmcorev1alpha1.PermissionClaim{{Resource: "configmaps"}},
			existing: []kcpapisv1alpha2.AcceptablePermissionClaim{
				withLabelSelector(rejected("", "configmaps", "", "get"), map[string]string{"mine": "yes"}),
			},
			want: []kcpapisv1alpha2.AcceptablePermissionClaim{
				withLabelSelector(accepted("", "configmaps", "", "get", "list"), map[string]string{"mine": "yes"}),
			},
		},
		{
			name:   "existing claims that are not listed stay as they are",
			claims: []pmcorev1alpha1.PermissionClaim{{Resource: "configmaps"}},
			existing: []kcpapisv1alpha2.AcceptablePermissionClaim{
				rejected("", "secrets", "", "get"),
				accepted("example.io", "gadgets", "hash1", "get"),
				rejected("", "pods", "", "get"),
			},
			want: []kcpapisv1alpha2.AcceptablePermissionClaim{
				rejected("", "secrets", "", "get"),
				accepted("example.io", "gadgets", "hash1", "get"),
				rejected("", "pods", "", "get"),
				accepted("", "configmaps", "", "get", "list"),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := desiredClaims(Wanted{Claims: tt.claims}, export, tt.existing)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("AcceptAll of another rule wins over the listed verbs", func(t *testing.T) {
		t.Parallel()
		w := Wanted{AcceptAll: true, Claims: []pmcorev1alpha1.PermissionClaim{{Resource: "secrets", Verbs: []string{"get"}}}}
		got := desiredClaims(w, exportWith(exportClaim("", "secrets", "", "get", "list")), nil)
		assert.Equal(t, []kcpapisv1alpha2.AcceptablePermissionClaim{accepted("", "secrets", "", "get", "list")}, got)
	})

	t.Run("does not share the verbs of the rule", func(t *testing.T) {
		t.Parallel()
		w := Wanted{Claims: []pmcorev1alpha1.PermissionClaim{{Resource: "secrets", Verbs: []string{"get"}}}}
		got := desiredClaims(w, export, nil)
		got[0].Verbs[0] = "changed"
		assert.Equal(t, []string{"get"}, w.Claims[0].Verbs)
	})
}

func TestClaimsEqual(t *testing.T) {
	t.Parallel()

	type claims = []kcpapisv1alpha2.AcceptablePermissionClaim

	emptySelector := accepted("", "configmaps", "", "get")
	emptySelector.Selector = kcpapisv1alpha2.PermissionClaimSelector{
		LabelSelector: metav1.LabelSelector{MatchLabels: map[string]string{}, MatchExpressions: []metav1.LabelSelectorRequirement{}},
		MatchAll:      true,
	}
	noVerbs := accepted("", "configmaps", "")
	emptyVerbs := accepted("", "configmaps", "")
	emptyVerbs.Verbs = []string{}
	expr := accepted("", "configmaps", "", "get")
	expr.Selector = kcpapisv1alpha2.PermissionClaimSelector{LabelSelector: metav1.LabelSelector{
		MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: metav1.LabelSelectorOpExists}},
	}}

	tests := []struct {
		name string
		a, b claims
		want bool
	}{
		{name: "nil and nil", want: true},
		{name: "nil and empty", a: nil, b: claims{}, want: true},
		{
			name: "same",
			a:    claims{accepted("", "configmaps", "", "get", "list")},
			b:    claims{accepted("", "configmaps", "", "get", "list")},
			want: true,
		},
		{
			name: "order of the claims",
			a:    claims{accepted("", "configmaps", "", "get"), rejected("", "secrets", "", "get"), accepted("a.io", "x", "h2", "get"), accepted("a.io", "x", "h1", "get")},
			b:    claims{accepted("a.io", "x", "h1", "get"), accepted("a.io", "x", "h2", "get"), rejected("", "secrets", "", "get"), accepted("", "configmaps", "", "get")},
			want: true,
		},
		{
			name: "order of the verbs",
			a:    claims{accepted("", "configmaps", "", "get", "list", "watch")},
			b:    claims{accepted("", "configmaps", "", "watch", "get", "list")},
			want: true,
		},
		{name: "nil and empty verbs", a: claims{noVerbs}, b: claims{emptyVerbs}, want: true},
		{
			name: "nil and empty selector fields",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{emptySelector},
			want: true,
		},
		{
			name: "length",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{accepted("", "configmaps", "", "get"), accepted("", "secrets", "", "get")},
			want: false,
		},
		{
			name: "one and none",
			a:    claims{accepted("", "configmaps", "", "get")},
			want: false,
		},
		{
			name: "state",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{rejected("", "configmaps", "", "get")},
			want: false,
		},
		{
			name: "verbs",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{accepted("", "configmaps", "", "get", "list")},
			want: false,
		},
		{
			name: "resource",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{accepted("", "secrets", "", "get")},
			want: false,
		},
		{
			name: "group",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{accepted("a.io", "configmaps", "", "get")},
			want: false,
		},
		{
			name: "identity",
			a:    claims{accepted("a.io", "x", "h1", "get")},
			b:    claims{accepted("a.io", "x", "h2", "get")},
			want: false,
		},
		{
			name: "selector: matchAll and labels",
			a:    claims{accepted("", "configmaps", "", "get")},
			b:    claims{withLabelSelector(accepted("", "configmaps", "", "get"), map[string]string{"a": "b"})},
			want: false,
		},
		{
			name: "selector: other labels",
			a:    claims{withLabelSelector(accepted("", "configmaps", "", "get"), map[string]string{"a": "c"})},
			b:    claims{withLabelSelector(accepted("", "configmaps", "", "get"), map[string]string{"a": "b"})},
			want: false,
		},
		{
			name: "selector: expressions",
			a:    claims{expr},
			b:    claims{accepted("", "configmaps", "", "get")},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, claimsEqual(tt.a, tt.b))
			assert.Equal(t, tt.want, claimsEqual(tt.b, tt.a), "symmetric")
		})
	}

	t.Run("does not reorder its arguments", func(t *testing.T) {
		t.Parallel()
		a := claims{accepted("", "secrets", "", "watch", "get"), accepted("", "configmaps", "", "get")}
		b := claims{accepted("", "configmaps", "", "get"), accepted("", "secrets", "", "get", "watch")}
		assert.True(t, claimsEqual(a, b))
		assert.Equal(t, "secrets", a[0].Resource)
		assert.Equal(t, []string{"watch", "get"}, a[0].Verbs)
	})
}
