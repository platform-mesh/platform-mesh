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

package authz

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// Keep the finalizer used by existing APIExportPolicy objects.
const policyFinalizer = "core.platform-mesh.io/authorization-projection"

// PolicyLabel marks the RBAC objects projected from one APIExportPolicy, by its UID.
const PolicyLabel = "authz.platform-mesh.io/policy"

var ErrUnsupportedCapability = errors.New("UnsupportedCapability")

// parseAllowExpression accepts the grammar pm-openfga-operator's
// parseAllowExpression (internal/subroutine/apiexportpolicy.go) accepts, so a
// policy means the same in both backends: an exact account path under
// root:orgs, or such a path with a trailing ":*" for the account and all of its
// descendants. ":root:orgs:*" is every organization and everything below it.
// Keep the two in step.
func parseAllowExpression(expr string) (path string, subtree bool, err error) {
	path = strings.TrimPrefix(expr, ":")
	if !strings.HasPrefix(path, "root:orgs:") {
		return "", false, fmt.Errorf("%w: only paths under root:orgs are portable", ErrUnsupportedCapability)
	}
	if rest, ok := strings.CutSuffix(path, ":*"); ok {
		path, subtree = rest, true
	}
	if strings.ContainsAny(path, "*?,") || strings.HasSuffix(path, ":") || strings.Contains(path, "::") {
		return "", false, fmt.Errorf("%w: only an exact path or a trailing :* is portable", ErrUnsupportedCapability)
	}
	return path, subtree, nil
}

// eligibleClusters returns, sorted and without duplicates, the logical clusters
// of the accounts the expressions match. Native RBAC has no hierarchy, so a
// subtree expression is expanded to the accounts that exist now.
func eligibleClusters(infos []pmcorev1alpha1.AccountInfo, expressions []string) ([]string, error) {
	type match struct {
		path    string
		subtree bool
	}
	matches := make([]match, 0, len(expressions))
	for _, expr := range expressions {
		path, subtree, err := parseAllowExpression(expr)
		if err != nil {
			return nil, err
		}
		matches = append(matches, match{path, subtree})
	}
	var clusters []string
	for i := range infos {
		account := infos[i].Spec.Account
		if account.Path == "" || account.GeneratedClusterId == "" {
			continue
		}
		for _, m := range matches {
			if account.Path == m.path || (m.subtree && strings.HasPrefix(account.Path, m.path+":")) {
				clusters = append(clusters, account.GeneratedClusterId)
				break
			}
		}
	}
	sort.Strings(clusters)
	return slices.Compact(clusters), nil
}

// Policy reconciles APIExportPolicy binding eligibility into native RBAC, for
// installations without OpenFGA. With OpenFGA, pm-openfga-operator projects
// APIExportPolicies itself. A provider's binding eligibility is independent of
// permissions on its resources.
//
// The expressions are expanded to the matching accounts and the provider
// workspace is made to match: kcp issues every consumer workspace's users a
// system:cluster:<id> group, and that group may bind the named export. A new
// account becomes eligible on the next reconciliation, not instantly.
func (r *Reconciler) Policy(ctx context.Context, c ctrlruntimeclient.Client, p *pmcorev1alpha1.APIExportPolicy) error { //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	const referenceKey = "authz.platform-mesh.io/projected-export-ref"
	reference, err := json.Marshal(p.Spec.APIExportRef)
	if err != nil {
		return err
	}
	oldReference := p.Annotations[referenceKey]
	if oldReference == "" {
		before := p.DeepCopy()
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Annotations[referenceKey] = string(reference)
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}
	if oldReference != string(reference) {
		previous := p.DeepCopy()
		if err := json.Unmarshal([]byte(oldReference), &previous.Spec.APIExportRef); err != nil {
			return err
		}
		if err := r.removeProjection(ctx, previous); err != nil {
			return err
		}
		before := p.DeepCopy()
		p.Status.ManagedAllowExpressions = nil
		if err := c.Status().Patch(ctx, p, ctrlruntimeclient.MergeFrom(before)); err != nil {
			return err
		}
		before = p.DeepCopy()
		p.Annotations[referenceKey] = string(reference)
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}

	if !p.DeletionTimestamp.IsZero() {
		if err := r.removeProjection(ctx, p); err != nil {
			return err
		}
		before := p.DeepCopy()
		p.Finalizers = slices.DeleteFunc(p.Finalizers, func(s string) bool { return s == policyFinalizer })
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}
	for _, expr := range p.Spec.AllowPathExpressions {
		if _, _, err := parseAllowExpression(expr); err != nil {
			return err
		}
	}
	// The finalizer comes before the first write, so deletion always cleans up.
	if !slices.Contains(p.Finalizers, policyFinalizer) {
		before := p.DeepCopy()
		p.Finalizers = append(p.Finalizers, policyFinalizer)
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}
	if r.Accounts == nil {
		return fmt.Errorf("account listing is not configured")
	}
	var infos pmcorev1alpha1.AccountInfoList
	if err := r.Accounts.List(ctx, &infos); err != nil {
		return fmt.Errorf("listing accounts: %w", err)
	}
	desired, err := eligibleClusters(infos.Items, p.Spec.AllowPathExpressions)
	if err != nil {
		return err
	}
	// The authorization export reaches the provider workspace because the
	// provider WorkspaceType binds it; its claims cover the labelled RBAC.
	provider, err := r.Workspaces.Authorization(p.Spec.APIExportRef.ClusterPath)
	if err != nil {
		return err
	}
	// The listing is empty until the cache has synced. An empty answer must not
	// revoke what an earlier run granted. A cache that has synced for only some
	// shards is not detected.
	if err := syncBindings(ctx, provider, p, desired, len(infos.Items) > 0); err != nil {
		return err
	}
	before := p.DeepCopy()
	p.Status.ManagedAllowExpressions = slices.Clone(p.Spec.AllowPathExpressions)
	meta.SetStatusCondition(&p.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionTrue, Reason: "Reconciled", Message: "binding eligibility projected", ObservedGeneration: p.Generation})
	if equality.Semantic.DeepEqual(before.Status, p.Status) {
		return nil
	}
	return c.Status().Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
}

func policyObjectName(p *pmcorev1alpha1.APIExportPolicy) string { //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	return "authz-poc-bind-" + string(p.UID)
}

// bucket spreads the consumers over 16 bindings by a hash of their cluster.
// The bucket of a consumer never changes, so adding one rewrites one binding,
// and no binding grows with the number of accounts.
func bucket(cluster string) string {
	sum := sha256.Sum256([]byte(cluster))
	return fmt.Sprintf("%x", sum[0]>>4)
}

// syncBindings makes the provider workspace hold exactly the desired consumers
// for the policy: one ClusterRole allowing bind on the export, and bucketed
// ClusterRoleBindings naming the consumers' system:cluster groups. Stale
// bindings are removed only with prune.
func syncBindings(ctx context.Context, provider ctrlruntimeclient.Client, p *pmcorev1alpha1.APIExportPolicy, desired []string, prune bool) error { //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	name := policyObjectName(p)
	labels := managedLabels()
	labels[PolicyLabel] = string(p.UID)
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if _, err := controllerutil.CreateOrUpdate(ctx, provider, role, func() error {
		role.Labels = labels
		role.Rules = []rbacv1.PolicyRule{{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiexports"}, ResourceNames: []string{p.Spec.APIExportRef.Name}, Verbs: []string{"bind"}}}
		return nil
	}); err != nil {
		return err
	}
	subjects := map[string][]rbacv1.Subject{}
	for _, cluster := range desired {
		key := bucket(cluster)
		subjects[key] = append(subjects[key], rbacv1.Subject{Kind: "Group", APIGroup: rbacv1.GroupName, Name: "system:cluster:" + cluster})
	}
	var existing rbacv1.ClusterRoleBindingList
	if err := provider.List(ctx, &existing, ctrlruntimeclient.MatchingLabels{PolicyLabel: string(p.UID)}); err != nil {
		return err
	}
	have := map[string]*rbacv1.ClusterRoleBinding{}
	for i := range existing.Items {
		have[existing.Items[i].Name] = &existing.Items[i]
	}
	var errs []error
	for key, want := range subjects {
		bindingName := name + "-" + key
		binding, ok := have[bindingName]
		delete(have, bindingName)
		if !ok {
			errs = append(errs, provider.Create(ctx, &rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: bindingName, Labels: labels},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
				Subjects:   want,
			}))
			continue
		}
		if !slices.Equal(binding.Subjects, want) {
			binding.Subjects = want
			errs = append(errs, provider.Update(ctx, binding))
		}
	}
	if prune {
		for _, stale := range have {
			if err := provider.Delete(ctx, stale); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// removeProjection deletes everything projected from the policy, found by its
// label rather than through the accounts it matched: those may be gone.
func (r *Reconciler) removeProjection(ctx context.Context, p *pmcorev1alpha1.APIExportPolicy) error { //nolint:staticcheck // RBAC binding experiment uses the compatibility API when OpenFGA is disabled.
	provider, err := r.Workspaces.Authorization(p.Spec.APIExportRef.ClusterPath)
	if err != nil {
		return err
	}
	selector := ctrlruntimeclient.MatchingLabels{PolicyLabel: string(p.UID)}
	var bindings rbacv1.ClusterRoleBindingList
	if err := provider.List(ctx, &bindings, selector); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	var roles rbacv1.ClusterRoleList
	if err := provider.List(ctx, &roles, selector); err != nil {
		return ctrlruntimeclient.IgnoreNotFound(err)
	}
	var errs []error
	for i := range bindings.Items {
		if err := provider.Delete(ctx, &bindings.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	for i := range roles.Items {
		if err := provider.Delete(ctx, &roles.Items[i]); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
