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
	"testing"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/bindings"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/steps"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

func export(path, name string) pmcorev1alpha1.ExportReference {
	return pmcorev1alpha1.ExportReference{Path: path, Name: name}
}

func binding(name string, ref pmcorev1alpha1.ExportReference, phase kcpapisv1alpha2.APIBindingPhaseType) kcpapisv1alpha2.APIBinding {
	return kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: kcpapisv1alpha2.APIBindingSpec{Reference: kcpapisv1alpha2.BindingReference{
			Export: &kcpapisv1alpha2.ExportBindingReference{Name: ref.Name, Path: ref.Path},
		}},
		Status: kcpapisv1alpha2.APIBindingStatus{Phase: phase},
	}
}

func rule(name string, types []string, exports ...pmcorev1alpha1.ExportReference) pmcorev1alpha1.APIBindingRule {
	r := pmcorev1alpha1.APIBindingRule{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: pmcorev1alpha1.APIBindingRuleSpec{Required: true}}
	term := pmcorev1alpha1.WorkspaceSelectorTerm{}
	for _, t := range types {
		term.WorkspaceTypes = append(term.WorkspaceTypes, pmcorev1alpha1.WorkspaceTypeReference{Name: t, Path: "root"})
	}
	r.Spec.Selector = []pmcorev1alpha1.WorkspaceSelectorTerm{term}
	for _, e := range exports {
		r.Spec.Bindings = append(r.Spec.Bindings, pmcorev1alpha1.RuleBinding{Export: e})
	}
	return r
}

var (
	core           = export(systemWorkspace, "core.platform-mesh.io")
	keycloakExport = export(systemWorkspace, "keycloak.platform-mesh.io")
	tenancy        = export("root", "tenancy.kcp.io")
	enrol          = export(systemWorkspace, pmcorev1alpha1.BindingsExportName)
)

const bound = kcpapisv1alpha2.APIBindingPhaseBound

func TestRuleBindings(t *testing.T) {
	rules := []pmcorev1alpha1.APIBindingRule{
		rule("core", []string{"org", "account"}, core),
		rule("keycloak", []string{"org"}, keycloakExport),
		rule("kcp-tenancy", []string{"org", "account"}, tenancy),
		rule("providers", []string{"provider"}, export(systemWorkspace, "providers.platform-mesh.io")),
	}
	// An account of the organization acme: its type extends root:account.
	account := bindings.Workspace{Path: "root:orgs:acme:team", Type: "root:acme-account", Types: []string{"root:acme-account", "root:account", "root:universal", "root:bindings"}}
	want := ruleBindings(rules, account)
	exports := make([]pmcorev1alpha1.ExportReference, 0, len(want))
	for _, w := range want {
		require.True(t, w.byRule)
		exports = append(exports, w.export)
	}
	require.Equal(t, []pmcorev1alpha1.ExportReference{enrol, tenancy, core}, exports, "the enrolment first, then what the rules select the type for")
	require.Equal(t, "rules [core]", want[2].why)
	require.Equal(t, []string{"core"}, want[2].rules)
	require.Empty(t, want[0].rules, "no rule asks for the binding that enrols the workspace")
}

func TestCheckBindings(t *testing.T) {
	want := []wantedBinding{
		{export: enrol, why: "enrols the workspace", byRule: true},
		{export: core, why: "rules [core]", byRule: true},
		{export: tenancy, why: "rules [kcp-tenancy]", byRule: true},
	}
	settled := []kcpapisv1alpha2.APIBinding{
		binding(enrol.Name, enrol, bound),
		binding(core.Name, core, bound),
		binding(tenancy.Name, tenancy, bound),
		// What a user bound is nobody's business.
		binding("anything", export("root:providers:httpbin", "httpbin.example.io"), bound),
	}
	require.NoError(t, checkBindings(want, settled, true))

	t.Run("the release: default bindings under generated names", func(t *testing.T) {
		defaults := []wantedBinding{{export: core, why: "default of root:org"}, {export: tenancy, why: "default of root:universal"}}
		have := []kcpapisv1alpha2.APIBinding{binding("core.platform-mesh.io-apyj6", core, bound), binding("tenancy.kcp.io-2tmvy", tenancy, bound)}
		require.NoError(t, checkBindings(defaults, have, false))
	})

	t.Run("missing and unbound are waited for", func(t *testing.T) {
		have := []kcpapisv1alpha2.APIBinding{binding(enrol.Name, enrol, bound), binding(core.Name, core, kcpapisv1alpha2.APIBindingPhaseBinding)}
		err := checkBindings(want, have, true)
		require.ErrorIs(t, err, wait.ErrNotReady)
		require.NotErrorIs(t, err, steps.ErrTerminal)
		require.ErrorContains(t, err, "missing [root:tenancy.kcp.io (rules [kcp-tenancy])]")
		require.ErrorContains(t, err, "not bound [root:platform-mesh-system:core.platform-mesh.io (rules [core])]")
	})

	t.Run("an export bound twice", func(t *testing.T) {
		have := append([]kcpapisv1alpha2.APIBinding{binding("core.platform-mesh.io-apyj6", core, bound)}, settled...)
		// For an export of a rule that is a rename half way: the binding
		// named after the export is there, the other one not gone yet.
		err := checkBindings(want, have, true)
		require.ErrorIs(t, err, wait.ErrNotReady)
		require.NotErrorIs(t, err, steps.ErrTerminal)
		require.ErrorContains(t, err, "bound twice: [root:platform-mesh-system:core.platform-mesh.io by [core.platform-mesh.io core.platform-mesh.io-apyj6]]")
		// Before the rules nothing renames, and nothing is asserted.
		require.NoError(t, checkBindings(want, have, false))

		// One that is on its way out does not count.
		now := metav1.Now()
		have[0].DeletionTimestamp = &now
		require.NoError(t, checkBindings(want, have, true))

		// For what no rule asks for nobody renames: twice stays twice.
		user := export("root:providers:httpbin", "httpbin.example.io")
		err = checkBindings(want, append(settled, binding("httpbin", user, bound)), true)
		require.ErrorIs(t, err, steps.ErrTerminal)
		require.ErrorContains(t, err, "httpbin.example.io by [anything httpbin]")
	})

	t.Run("a binding of a rule under a generated name", func(t *testing.T) {
		have := []kcpapisv1alpha2.APIBinding{binding(enrol.Name, enrol, bound), binding("core.platform-mesh.io-apyj6", core, bound), binding(tenancy.Name, tenancy, bound)}
		// The controller has not got to it yet.
		err := checkBindings(want, have, true)
		require.ErrorIs(t, err, wait.ErrNotReady)
		require.NotErrorIs(t, err, steps.ErrTerminal)
		require.ErrorContains(t, err, "not named after their APIExport: [root:platform-mesh-system:core.platform-mesh.io (rules [core]) is bound by [core.platform-mesh.io-apyj6]]")
	})

	t.Run("exports that share a name", func(t *testing.T) {
		other := export("root:elsewhere", core.Name)
		both := append([]wantedBinding{{export: other, why: "rules [other]", byRule: true}}, want...)
		have := append([]kcpapisv1alpha2.APIBinding{binding(core.Name+"-1a2b3", other, bound)}, settled...)
		require.NoError(t, checkBindings(both, have, true), "only one of them can be named after it")
	})
}

// managedBinding is a bound APIBinding as the controller leaves it: labelled,
// and annotated with the rules that ask for it.
func managedBinding(name string, ref pmcorev1alpha1.ExportReference, rules string) kcpapisv1alpha2.APIBinding {
	b := binding(name, ref, bound)
	b.Labels = map[string]string{pmcorev1alpha1.ManagedBindingLabel: "true"}
	if rules != "" {
		b.Annotations = map[string]string{pmcorev1alpha1.BindingRulesAnnotation: rules}
	}
	return b
}

func TestEnrolment(t *testing.T) {
	require.Nil(t, enrolment([]kcpapisv1alpha2.APIBinding{binding(core.Name, core, bound)}))
	// Only the export of the platform enrols.
	require.Nil(t, enrolment([]kcpapisv1alpha2.APIBinding{binding(enrol.Name, export("root:elsewhere", enrol.Name), bound)}))
	have := []kcpapisv1alpha2.APIBinding{binding(core.Name, core, bound), managedBinding(enrol.Name, enrol, "")}
	require.Equal(t, enrol.Name, enrolment(have).Name)
	now := metav1.Now()
	have[1].DeletionTimestamp = &now
	require.Nil(t, enrolment(have), "one that is on its way out does not count")
}

func TestCheckManaged(t *testing.T) {
	want := []wantedBinding{
		{export: enrol, why: "enrols the workspace", byRule: true},
		{export: core, why: "rules [core org]", byRule: true, rules: []string{"core", "org"}},
		{export: tenancy, why: "default of root:universal"},
	}
	settled := func() []kcpapisv1alpha2.APIBinding {
		return []kcpapisv1alpha2.APIBinding{
			managedBinding(enrol.Name, enrol, ""),
			managedBinding(core.Name, core, "core,org"),
			// A default of a WorkspaceType and what a user bound are nobody's
			// business.
			binding("tenancy.kcp.io-2tmvy", tenancy, bound),
			binding("anything", export("root:providers:httpbin", "httpbin.example.io"), bound),
		}
	}
	require.NoError(t, checkManaged(want, settled()))

	for name, tc := range map[string]struct {
		change func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding
		err    string
	}{
		"a binding of a rule that is not managed": {
			change: func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding {
				have[1].Labels = nil
				return have
			},
			err: "APIBinding core.platform-mesh.io of root:platform-mesh-system:core.platform-mesh.io (rules [core org]) is not labelled bindings.core.platform-mesh.io/managed",
		},
		"a binding that names other rules": {
			change: func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding {
				have[1].Annotations[pmcorev1alpha1.BindingRulesAnnotation] = "core"
				return have
			},
			err: `names the rules "core", want "core,org"`,
		},
		"the enrolment naming a rule": {
			change: func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding {
				have[0].Annotations = map[string]string{pmcorev1alpha1.BindingRulesAnnotation: "core"}
				return have
			},
			err: `APIBinding bindings.core.platform-mesh.io of root:platform-mesh-system:bindings.core.platform-mesh.io names the rules "core", want ""`,
		},
		"a binding of a rule marked stale": {
			change: func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding {
				have[1].Annotations[pmcorev1alpha1.StaleBindingAnnotation] = "true"
				return have
			},
			err: "core.platform-mesh.io (rules [core org]) is marked stale",
		},
		"a rename half way": {
			change: func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding {
				old := binding("core.platform-mesh.io-apyj6", core, bound)
				now := metav1.Now()
				old.DeletionTimestamp = &now
				return append(have, old)
			},
			err: "APIBinding core.platform-mesh.io-apyj6 of root:platform-mesh-system:core.platform-mesh.io (rules [core org]) is being deleted",
		},
		"a binding no rule asks for that names one": {
			change: func(have []kcpapisv1alpha2.APIBinding) []kcpapisv1alpha2.APIBinding {
				return append(have, managedBinding(keycloakExport.Name, keycloakExport, "keycloak"))
			},
			err: `APIBinding keycloak.platform-mesh.io of root:platform-mesh-system:keycloak.platform-mesh.io names the rules "keycloak", and no rule asks for it`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkManaged(want, tc.change(settled()))
			require.ErrorIs(t, err, wait.ErrNotReady)
			require.NotErrorIs(t, err, steps.ErrTerminal)
			require.ErrorContains(t, err, tc.err)
		})
	}

	t.Run("a stale binding is left alone", func(t *testing.T) {
		stale := managedBinding(keycloakExport.Name, keycloakExport, "")
		stale.Annotations = map[string]string{pmcorev1alpha1.StaleBindingAnnotation: "true"}
		require.NoError(t, checkManaged(want, append(settled(), stale)))
	})
}
