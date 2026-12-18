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
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	gcerrors "go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// ExtraDefaultBindingLabel marks the APIBindingRules made from
	// spec.kcp.extraDefaultAPIBindings of the PlatformMesh.
	ExtraDefaultBindingLabel = "core.platform-mesh.io/extra-default-binding"

	platformMeshSystemWorkspace = "root:platform-mesh-system"

	extraBindingRulePrefix = "extra-"
	// A DNS-1123 label, so the name fits wherever it ends up.
	extraBindingRuleNameMax = 63
	extraBindingRuleHashLen = 8
)

var notDNSLabelChars = regexp.MustCompile(`[^a-z0-9]+`)

// extraBindingRuleKey is what one APIBindingRule stands for: entries of
// extraDefaultAPIBindings with the same key end up in the same rule.
type extraBindingRuleKey struct {
	workspaceTypePath string
	export            string
}

func (k extraBindingRuleKey) String() string { return k.workspaceTypePath + "|" + k.export }

func (k extraBindingRuleKey) hash() string {
	sum := sha256.Sum256([]byte(k.String()))
	return hex.EncodeToString(sum[:])[:extraBindingRuleHashLen]
}

// baseName is "extra-<workspaceTypePath>-<export>" as a DNS-1123 label: lower
// case, every run of other characters a "-", and cut to 63 characters with a
// hash of the key at the end when it is longer.
func (k extraBindingRuleKey) baseName() string {
	name := extraBindingRulePrefix + strings.Trim(notDNSLabelChars.ReplaceAllString(strings.ToLower(k.workspaceTypePath+"-"+k.export), "-"), "-")
	if len(name) <= extraBindingRuleNameMax {
		return name
	}
	return withHashSuffix(name, k.hash())
}

func withHashSuffix(name, hash string) string {
	keep := extraBindingRuleNameMax - len(hash) - 1
	if len(name) > keep {
		name = name[:keep]
	}
	return strings.TrimRight(name, "-") + "-" + hash
}

// extraBindingRules returns the APIBindingRules of
// spec.kcp.extraDefaultAPIBindings, sorted by name: one rule for every
// WorkspaceType and export, required, as the default binding it replaces was.
// Entries that differ in the path of the export only share a rule. Two rules
// whose names come out the same both get the hash of their key appended, so a
// name never depends on the order of the entries. Entries that cannot make a
// rule are logged and left out.
func extraBindingRules(log *logger.Logger, inst *pmcorev1alpha1.PlatformMesh) []*pmcorev1alpha1.APIBindingRule {
	rules := map[extraBindingRuleKey]*pmcorev1alpha1.APIBindingRule{}
	for _, entry := range inst.Spec.Kcp.ExtraDefaultAPIBindings {
		lastColon := strings.LastIndex(entry.WorkspaceTypePath, ":")
		if lastColon <= 0 || lastColon == len(entry.WorkspaceTypePath)-1 {
			log.Warn().Str("workspaceTypePath", entry.WorkspaceTypePath).Str("export", entry.Export).
				Msg("Invalid workspaceTypePath for extraDefaultAPIBinding, skipping. Must be '<workspace path>:<type name>'.")
			continue
		}
		if entry.Export == "" || entry.Path == "" {
			log.Warn().Str("workspaceTypePath", entry.WorkspaceTypePath).Str("export", entry.Export).Str("path", entry.Path).
				Msg("extraDefaultAPIBinding without export or path, skipping")
			continue
		}

		key := extraBindingRuleKey{workspaceTypePath: entry.WorkspaceTypePath, export: entry.Export}
		rule, ok := rules[key]
		if !ok {
			rule = &pmcorev1alpha1.APIBindingRule{
				TypeMeta: metav1.TypeMeta{APIVersion: pmcorev1alpha1.SchemeGroupVersion.String(), Kind: "APIBindingRule"},
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{ExtraDefaultBindingLabel: "true"},
				},
				Spec: pmcorev1alpha1.APIBindingRuleSpec{
					Selector: []pmcorev1alpha1.WorkspaceSelectorTerm{{
						WorkspaceTypes: []pmcorev1alpha1.WorkspaceTypeReference{{
							Name: entry.WorkspaceTypePath[lastColon+1:],
							Path: entry.WorkspaceTypePath[:lastColon],
						}},
					}},
					// A default binding held the workspace until it was bound.
					Required: true,
				},
			}
			rules[key] = rule
		}
		export := pmcorev1alpha1.ExportReference{Name: entry.Export, Path: entry.Path}
		if !slices.ContainsFunc(rule.Spec.Bindings, func(b pmcorev1alpha1.RuleBinding) bool { return b.Export == export }) {
			rule.Spec.Bindings = append(rule.Spec.Bindings, pmcorev1alpha1.RuleBinding{Export: export})
		}
	}

	byBaseName := map[string][]extraBindingRuleKey{}
	for key := range rules {
		byBaseName[key.baseName()] = append(byBaseName[key.baseName()], key)
	}
	out := make([]*pmcorev1alpha1.APIBindingRule, 0, len(rules))
	for name, keys := range byBaseName {
		for _, key := range keys {
			rule := rules[key]
			rule.Name = name
			if len(keys) > 1 {
				rule.Name = withHashSuffix(name, key.hash())
			}
			slices.SortFunc(rule.Spec.Bindings, func(a, b pmcorev1alpha1.RuleBinding) int {
				return strings.Compare(a.Export.Path, b.Export.Path)
			})
			out = append(out, rule)
		}
	}
	slices.SortFunc(out, func(a, b *pmcorev1alpha1.APIBindingRule) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// applyExtraBindingRules makes the APIBindingRules in
// root:platform-mesh-system those of spec.kcp.extraDefaultAPIBindings: it
// applies one for every entry and deletes the ones it made for entries that
// are gone. The APIBindings a deleted rule asked for stay.
//
// Right after an upgrade the APIBindingRule API may not be served yet. With
// rules to apply that is an error, which has the reconciliation retried; with
// none there is nothing to do.
func (r *KcpsetupSubroutine) applyExtraBindingRules(ctx context.Context, config *rest.Config, inst *pmcorev1alpha1.PlatformMesh) error {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("subroutine", r.GetName())

	rules := extraBindingRules(log, inst)

	cl, err := r.kcpHelper.NewKcpClient(config, platformMeshSystemWorkspace)
	if err != nil {
		return gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", platformMeshSystemWorkspace)
	}

	var existing pmcorev1alpha1.APIBindingRuleList
	if err := cl.List(ctx, &existing, ctrlruntimeclient.MatchingLabels{ExtraDefaultBindingLabel: "true"}); err != nil {
		if apiNotServed(err) {
			if len(rules) == 0 {
				return nil
			}
			return gcerrors.Wrap(err, "APIBindingRule API is not served in %s yet, retrying", platformMeshSystemWorkspace)
		}
		return gcerrors.Wrap(err, "Failed to list APIBindingRules in %s", platformMeshSystemWorkspace)
	}

	wanted := make(map[string]struct{}, len(rules))
	for _, rule := range rules {
		wanted[rule.Name] = struct{}{}

		content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(rule)
		if err != nil {
			return gcerrors.Wrap(err, "Failed to convert APIBindingRule %s to unstructured", rule.Name)
		}
		obj := &unstructured.Unstructured{Object: content}
		// Not the operator's to apply.
		unstructured.RemoveNestedField(obj.Object, "status")
		unstructured.RemoveNestedField(obj.Object, "metadata", "creationTimestamp")

		if err := cl.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(obj),
			ctrlruntimeclient.FieldOwner(fieldManagerKcpSetup), ctrlruntimeclient.ForceOwnership); err != nil {
			return gcerrors.Wrap(err, "Failed to apply APIBindingRule %s", rule.Name)
		}
		log.Debug().Str("rule", rule.Name).Msg("Applied APIBindingRule for extraDefaultAPIBinding")
	}

	for i := range existing.Items {
		stale := &existing.Items[i]
		if _, ok := wanted[stale.Name]; ok {
			continue
		}
		if err := cl.Delete(ctx, stale); err != nil && !apierrors.IsNotFound(err) {
			return gcerrors.Wrap(err, "Failed to delete APIBindingRule %s", stale.Name)
		}
		log.Info().Str("rule", stale.Name).Msg("Deleted APIBindingRule of a removed extraDefaultAPIBinding")
	}
	return nil
}

// apiNotServed is true when the workspace does not serve the kind (yet).
func apiNotServed(err error) bool {
	return meta.IsNoMatchError(err) || apierrors.IsNotFound(err)
}
