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

package subroutines

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func extraBindingsTestLogger(t *testing.T) *logger.Logger {
	t.Helper()
	cfg := logger.DefaultConfig()
	cfg.NoJSON = true
	log, err := logger.New(cfg)
	require.NoError(t, err)
	return log
}

func platformMeshWithExtraBindings(entries ...pmcorev1alpha1.DefaultAPIBindingConfiguration) *pmcorev1alpha1.PlatformMesh {
	return &pmcorev1alpha1.PlatformMesh{Spec: pmcorev1alpha1.PlatformMeshSpec{
		Kcp: pmcorev1alpha1.Kcp{ExtraDefaultAPIBindings: entries},
	}}
}

func ruleNames(rules []*pmcorev1alpha1.APIBindingRule) []string {
	names := make([]string, 0, len(rules))
	for _, rule := range rules {
		names = append(names, rule.Name)
	}
	return names
}

func TestExtraBindingRules(t *testing.T) {
	t.Parallel()
	log := extraBindingsTestLogger(t)

	t.Run("one required rule for an entry", func(t *testing.T) {
		t.Parallel()
		rules := extraBindingRules(log, platformMeshWithExtraBindings(pmcorev1alpha1.DefaultAPIBindingConfiguration{
			WorkspaceTypePath: "root:orgs:Account", Export: "services.example.io", Path: "root:exports",
		}))

		require.Len(t, rules, 1)
		rule := rules[0]
		assert.Equal(t, "extra-root-orgs-account-services-example-io", rule.Name)
		assert.Equal(t, map[string]string{ExtraDefaultBindingLabel: "true"}, rule.Labels)
		assert.Equal(t, pmcorev1alpha1.APIBindingRuleSpec{
			// Split at the last colon.
			Selector: []pmcorev1alpha1.WorkspaceSelectorTerm{{
				WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{{Name: "Account", Path: "root:orgs"}},
			}},
			Bindings: []pmcorev1alpha1.RuleBinding{{
				Export: pmcorev1alpha1.ExportReference{Name: "services.example.io", Path: "root:exports"},
			}},
			Required: true,
		}, rule.Spec)
	})

	t.Run("entries that cannot make a rule are left out", func(t *testing.T) {
		t.Parallel()
		rules := extraBindingRules(log, platformMeshWithExtraBindings(
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "no-colon", Export: "a", Path: "root:exports"},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: ":account", Export: "a", Path: "root:exports"},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:", Export: "a", Path: "root:exports"},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "", Path: "root:exports"},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "a", Path: ""},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "valid", Path: "root:exports"},
		))

		assert.Equal(t, []string{"extra-root-account-valid"}, ruleNames(rules))
	})

	t.Run("a long name is cut and keeps a hash", func(t *testing.T) {
		t.Parallel()
		long := strings.Repeat("very-long-", 8)
		first := pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: long + "one.example.io", Path: "root:exports"}
		second := pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: long + "two.example.io", Path: "root:exports"}

		names := ruleNames(extraBindingRules(log, platformMeshWithExtraBindings(first, second)))

		require.Len(t, names, 2)
		assert.NotEqual(t, names[0], names[1])
		for _, name := range names {
			assert.LessOrEqual(t, len(name), 63)
			assert.Empty(t, validation.IsDNS1123Label(name), name)
		}
		assert.ElementsMatch(t, names, ruleNames(extraBindingRules(log, platformMeshWithExtraBindings(second, first))), "the order of the entries does not matter")
	})

	t.Run("entries of one WorkspaceType and export share a rule", func(t *testing.T) {
		t.Parallel()
		rules := extraBindingRules(log, platformMeshWithExtraBindings(
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "services", Path: "root:two"},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "services", Path: "root:one"},
			pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "services", Path: "root:one"},
		))

		require.Len(t, rules, 1)
		assert.Equal(t, "extra-root-account-services", rules[0].Name)
		assert.Equal(t, []pmcorev1alpha1.RuleBinding{
			{Export: pmcorev1alpha1.ExportReference{Name: "services", Path: "root:one"}},
			{Export: pmcorev1alpha1.ExportReference{Name: "services", Path: "root:two"}},
		}, rules[0].Spec.Bindings)
	})

	t.Run("rules whose names collide are told apart by a hash", func(t *testing.T) {
		t.Parallel()
		// Both are "extra-root-a-b-services" once the colons are gone.
		first := pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:a-b", Export: "services", Path: "root:exports"}
		second := pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:a:b", Export: "services", Path: "root:exports"}

		rules := extraBindingRules(log, platformMeshWithExtraBindings(first, second))

		require.Len(t, rules, 2)
		assert.NotEqual(t, rules[0].Name, rules[1].Name)
		byType := map[string]string{}
		for _, rule := range rules {
			assert.True(t, strings.HasPrefix(rule.Name, "extra-root-a-b-services-"), rule.Name)
			assert.Empty(t, validation.IsDNS1123Label(rule.Name), rule.Name)
			byType[rule.Spec.Selector[0].WorkspaceTypes[0].Name] = rule.Name
		}
		swapped := map[string]string{}
		for _, rule := range extraBindingRules(log, platformMeshWithExtraBindings(second, first)) {
			swapped[rule.Spec.Selector[0].WorkspaceTypes[0].Name] = rule.Name
		}
		assert.Equal(t, byType, swapped, "the order of the entries does not matter")
	})
}

func extraBindingRulesScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	_ = pmcorev1alpha1.AddToScheme(scheme)
	return scheme
}

func listRules(t *testing.T, cl ctrlruntimeclient.Client) map[string]pmcorev1alpha1.APIBindingRule {
	t.Helper()
	var list pmcorev1alpha1.APIBindingRuleList
	require.NoError(t, cl.List(t.Context(), &list))
	out := map[string]pmcorev1alpha1.APIBindingRule{}
	for _, rule := range list.Items {
		out[rule.Name] = rule
	}
	return out
}

func TestApplyExtraBindingRules(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(t.Context(), keys.LoggerCtxKey, extraBindingsTestLogger(t))

	subroutine := func(cl ctrlruntimeclient.Client) *KcpsetupSubroutine {
		helper := new(mocks.KcpHelper)
		helper.EXPECT().NewKcpClient(mock.Anything, "root:platform-mesh-system").Return(cl, nil)
		return NewKcpsetupSubroutine(nil, helper, defaultTestOperatorConfig(), ManifestStructureTest, "https://kcp.example.com")
	}
	services := pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:account", Export: "services", Path: "root:exports"}
	storage := pmcorev1alpha1.DefaultAPIBindingConfiguration{WorkspaceTypePath: "root:org", Export: "storage", Path: "root:exports"}

	t.Run("applies the rules and deletes those of removed entries", func(t *testing.T) {
		t.Parallel()
		// Not made from extraDefaultAPIBindings: from the kcp manifests.
		foreign := &pmcorev1alpha1.APIBindingRule{ObjectMeta: metav1.ObjectMeta{Name: "openfga-providers"}}
		cl := fake.NewClientBuilder().WithScheme(extraBindingRulesScheme()).WithObjects(foreign).Build()
		sub := subroutine(cl)

		require.NoError(t, sub.ApplyExtraBindingRules(ctx, &rest.Config{}, platformMeshWithExtraBindings(services, storage, pmcorev1alpha1.DefaultAPIBindingConfiguration{
			WorkspaceTypePath: "invalid", Export: "x", Path: "root:exports",
		})))

		rules := listRules(t, cl)
		require.Len(t, rules, 3)
		rule := rules["extra-root-account-services"]
		assert.Equal(t, "true", rule.Labels[ExtraDefaultBindingLabel])
		assert.True(t, rule.Spec.Required)
		assert.Equal(t, []pmcorev1alpha1.WorkspaceSelectorTerm{{
			WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{{Name: "account", Path: "root"}},
		}}, rule.Spec.Selector)
		assert.Equal(t, pmcorev1alpha1.ExportReference{Name: "services", Path: "root:exports"}, rule.Spec.Bindings[0].Export)
		assert.Contains(t, rules, "extra-root-org-storage")

		require.NoError(t, sub.ApplyExtraBindingRules(ctx, &rest.Config{}, platformMeshWithExtraBindings(storage)))

		rules = listRules(t, cl)
		assert.NotContains(t, rules, "extra-root-account-services")
		assert.Contains(t, rules, "extra-root-org-storage")
		assert.Contains(t, rules, "openfga-providers", "a rule without the label is not the operator's to delete")

		require.NoError(t, sub.ApplyExtraBindingRules(ctx, &rest.Config{}, platformMeshWithExtraBindings()))

		rules = listRules(t, cl)
		assert.Len(t, rules, 1)
		assert.Contains(t, rules, "openfga-providers")
	})

	notServed := func() ctrlruntimeclient.Client {
		return fake.NewClientBuilder().WithScheme(extraBindingRulesScheme()).WithInterceptorFuncs(interceptor.Funcs{
			List: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.ObjectList, ...ctrlruntimeclient.ListOption) error {
				return &meta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "core.platform-mesh.io", Kind: "APIBindingRule"}, SearchedVersions: []string{"v1alpha1"}}
			},
		}).Build()
	}

	// Right after an upgrade: the export that serves the kind was just applied.
	t.Run("an API that is not served yet is retried", func(t *testing.T) {
		t.Parallel()
		err := subroutine(notServed()).ApplyExtraBindingRules(ctx, &rest.Config{}, platformMeshWithExtraBindings(services))

		require.Error(t, err)
		assert.Contains(t, err.Error(), "not served")
	})

	t.Run("an API that is not served is no error without entries", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, subroutine(notServed()).ApplyExtraBindingRules(ctx, &rest.Config{}, platformMeshWithExtraBindings()))
	})
}
