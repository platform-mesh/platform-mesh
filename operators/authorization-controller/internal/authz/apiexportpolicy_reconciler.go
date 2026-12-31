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
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
)

// The kube backend uses the core APIExportPolicy because the openfga.platform-mesh.io group is absent.
//
//nolint:staticcheck
type (
	apiExportPolicy     = pmcorev1alpha1.APIExportPolicy
	apiExportPolicyList = pmcorev1alpha1.APIExportPolicyList
)

const policyFinalizer = pmauthorization.GroupName + "/apiexportpolicy"

var errUnsupportedCapability = errors.New("UnsupportedCapability")

const (
	policyExport      = "policies"
	policyRBACRequest = "policy-rbac"
)

// APIExportPolicyReconciler reconciles exporter-side bind permission in kube mode.
type APIExportPolicyReconciler struct {
	System, Authorization ClientFor
	Accounts, Policies    Lister
}

func (r *APIExportPolicyReconciler) SetupWithManager(mgr mcmanager.Manager, started func()) error {
	authorization := mcbuilder.WithClusterFilter(fromExport("assignments"))
	return mcbuilder.ControllerManagedBy(mgr).Named("api-export-policy").
		WatchesRawSource(source.TypedFunc[mcreconcile.Request](func(_ context.Context, _ workqueue.TypedRateLimitingInterface[mcreconcile.Request]) error {
			started()
			return nil
		})).
		Watches(&rbacv1.ClusterRole{}, policyRBACEvent, authorization).
		Watches(&rbacv1.ClusterRoleBinding{}, policyRBACEvent, authorization).
		For(&apiExportPolicy{}, mcbuilder.WithClusterFilter(fromExport(policyExport))).
		Watches(&pmcorev1alpha1.AccountInfo{}, r.accountInfoEvent, mcbuilder.WithClusterFilter(fromExport("core"))).
		Watches(&kcpcorev1alpha1.LogicalCluster{}, r.accountInfoEvent, mcbuilder.WithClusterFilter(fromExport("core"))).
		Complete(r)
}

func (r *APIExportPolicyReconciler) accountInfoEvent(_ multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	return handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, _ ctrlruntimeclient.Object) []mcreconcile.Request {
		var policies apiExportPolicyList
		if err := r.Policies.List(ctx, &policies); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "Listing APIExportPolicies")
			return nil
		}
		requests := make([]mcreconcile.Request, 0, len(policies.Items))
		for i := range policies.Items {
			policy := &policies.Items[i]
			if workspace := logicalcluster.From(policy).String(); workspace != "" {
				requests = append(requests, mcreconcile.Request{
					ClusterName: multicluster.ClusterName(policyExport + "/" + workspace),
					Request:     ctrl.Request{NamespacedName: ctrlruntimeclient.ObjectKeyFromObject(policy)},
				})
			}
		}
		return requests
	})
}

func policyRBACEvent(_ multicluster.ClusterName, _ cluster.Cluster) handler.TypedEventHandler[ctrlruntimeclient.Object, mcreconcile.Request] {
	return handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, obj ctrlruntimeclient.Object) []mcreconcile.Request {
		uid := obj.GetLabels()[pmauthorization.PolicyLabel]
		if uid == "" || obj.GetLabels()[pmauthorization.ManagedLabel] != "true" {
			return nil
		}
		return []mcreconcile.Request{{
			ClusterName: policyRBACRequest,
			Request:     ctrl.Request{NamespacedName: ctrlruntimeclient.ObjectKey{Name: uid}},
		}}
	})
}

func (r *APIExportPolicyReconciler) policyRequestForUID(ctx context.Context, uid string) (mcreconcile.Request, error) {
	var policies apiExportPolicyList
	if err := r.Policies.List(ctx, &policies); err != nil {
		return mcreconcile.Request{}, fmt.Errorf("finding policy with UID %s: %w", uid, err)
	}
	for i := range policies.Items {
		policy := &policies.Items[i]
		if string(policy.UID) == uid {
			return mcreconcile.Request{
				ClusterName: multicluster.ClusterName(policyExport + "/" + logicalcluster.From(policy).String()),
				Request:     ctrl.Request{NamespacedName: ctrlruntimeclient.ObjectKeyFromObject(policy)},
			}, nil
		}
	}
	return mcreconcile.Request{}, nil
}

func (r *APIExportPolicyReconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	var expectedUID string
	if req.ClusterName == policyRBACRequest {
		expectedUID = req.Name
		var err error
		req, err = r.policyRequestForUID(ctx, expectedUID)
		if err != nil {
			return ctrl.Result{}, err
		}
	}
	workspace, ok := strings.CutPrefix(string(req.ClusterName), policyExport+"/")
	if !ok || workspace == "" {
		return ctrl.Result{}, nil
	}
	system, err := r.System(workspace)
	if err != nil {
		return ctrl.Result{}, err
	}
	var policy apiExportPolicy
	if err := system.Get(ctx, req.NamespacedName, &policy); err != nil {
		return ctrl.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}
	if expectedUID != "" && string(policy.UID) != expectedUID {
		return ctrl.Result{}, nil
	}
	err = r.reconcilePolicy(ctx, system, &policy)
	if err == nil {
		return ctrl.Result{}, nil
	}
	unsupported := errors.Is(err, errUnsupportedCapability)
	reason := "ReconciliationFailed"
	if unsupported {
		reason = "UnsupportedCapability"
	}
	before := policy.DeepCopy()
	if meta.SetStatusCondition(&policy.Status.Conditions, metav1.Condition{
		Type: "Reconciled", Status: metav1.ConditionFalse, Reason: reason,
		Message: err.Error(), ObservedGeneration: policy.Generation,
	}) {
		if statusErr := system.Status().Patch(ctx, &policy, ctrlruntimeclient.MergeFrom(before)); statusErr != nil {
			return ctrl.Result{}, fmt.Errorf("updating policy status: %w (reconciliation: %v)", statusErr, err)
		}
	}
	if unsupported {
		return ctrl.Result{}, nil
	}
	if errors.Is(err, multicluster.ErrClusterNotFound) {
		// The provider workspace might still be binding the authorization export.
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{}, err
}

// parseAllowExpression accepts the grammar pm-openfga-operator's
// parseAllowExpression (internal/subroutine/apiexportpolicy.go) accepts, so a
// policy means the same in both backends: an exact account path under
// root:orgs, or such a path with a trailing ":*" for the account and all of its
// descendants. ":root:orgs:*" is every organization and everything below it.
// Keep the two in step.
func parseAllowExpression(expr string) (path string, subtree bool, err error) {
	path = strings.TrimPrefix(expr, ":")
	if !strings.HasPrefix(path, "root:orgs:") {
		return "", false, fmt.Errorf("%w: only paths under root:orgs are portable", errUnsupportedCapability)
	}
	if rest, ok := strings.CutSuffix(path, ":*"); ok {
		path, subtree = rest, true
	}
	if strings.ContainsAny(path, "*?,") || strings.HasSuffix(path, ":") || strings.Contains(path, "::") {
		return "", false, fmt.Errorf("%w: only an exact path or a trailing :* is portable", errUnsupportedCapability)
	}
	return path, subtree, nil
}

// eligibleClusters returns, sorted and without duplicates, the logical clusters
// of the accounts the expressions match. Native RBAC has no hierarchy, so a
// subtree expression is expanded to the accounts that exist now.
func eligibleClusters(accounts []pmcorev1alpha1.AccountLocation, expressions []string) ([]string, error) {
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
	for _, account := range accounts {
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

// policyAccounts joins the core cache's two lists by kcp workspace identity.
// AccountInfo signals whether the workspace is an account. kcp supplies the
// workspace ID and path used for eligibility.
func policyAccounts(ctx context.Context, core Lister) ([]pmcorev1alpha1.AccountLocation, error) {
	var infos pmcorev1alpha1.AccountInfoList
	if err := core.List(ctx, &infos); err != nil {
		return nil, fmt.Errorf("listing accounts: %w", err)
	}
	var clusters kcpcorev1alpha1.LogicalClusterList
	if err := core.List(ctx, &clusters); err != nil {
		return nil, fmt.Errorf("listing logical clusters: %w", err)
	}
	paths := make(map[string]string, len(clusters.Items))
	for i := range clusters.Items {
		workspace := &clusters.Items[i]
		paths[logicalcluster.From(workspace).String()] = workspace.Annotations["kcp.io/path"]
	}
	var accounts []pmcorev1alpha1.AccountLocation
	for i := range infos.Items {
		info := &infos.Items[i]
		if info.Name != "account" || !info.DeletionTimestamp.IsZero() {
			continue
		}
		workspace := logicalcluster.From(info).String()
		path := paths[workspace]
		if workspace == "" || path == "" {
			return nil, fmt.Errorf("waiting for trusted metadata for account workspace %q", workspace)
		}
		accounts = append(accounts, pmcorev1alpha1.AccountLocation{GeneratedClusterId: workspace, Path: path})
	}
	return accounts, nil
}

// reconcilePolicy grants APIExport binding eligibility through native RBAC.
// A provider's binding eligibility is independent of permissions on its resources.
//
// The expressions are expanded to the matching accounts and the provider
// workspace is made to match: kcp issues every consumer workspace's users a
// system:cluster:<id> group, and that group may bind the named export. A new
// account becomes eligible on the next reconciliation, not instantly.
func (r *APIExportPolicyReconciler) reconcilePolicy(ctx context.Context, c ctrlruntimeclient.Client, p *apiExportPolicy) error {
	reference, err := json.Marshal(p.Spec.APIExportRef)
	if err != nil {
		return err
	}
	oldReference := p.Annotations[pmauthorization.ExportRefAnnotation]
	if oldReference == "" {
		before := p.DeepCopy()
		if p.Annotations == nil {
			p.Annotations = map[string]string{}
		}
		p.Annotations[pmauthorization.ExportRefAnnotation] = string(reference)
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}
	if oldReference != string(reference) {
		previous := p.DeepCopy()
		if err := json.Unmarshal([]byte(oldReference), &previous.Spec.APIExportRef); err != nil {
			return err
		}
		if err := r.removePolicyBindings(ctx, previous); err != nil {
			return err
		}
		before := p.DeepCopy()
		p.Status.ManagedAllowExpressions = nil
		if err := c.Status().Patch(ctx, p, ctrlruntimeclient.MergeFrom(before)); err != nil {
			return err
		}
		before = p.DeepCopy()
		p.Annotations[pmauthorization.ExportRefAnnotation] = string(reference)
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}

	if !p.DeletionTimestamp.IsZero() {
		if err := r.removePolicyBindings(ctx, p); err != nil {
			return err
		}
		before := p.DeepCopy()
		p.Finalizers = slices.DeleteFunc(p.Finalizers, func(s string) bool { return s == policyFinalizer })
		return c.Patch(ctx, p, ctrlruntimeclient.MergeFrom(before))
	}
	// An unsupported expression grants nothing. It is reported once the others
	// apply, as access removed in the same edit has to go.
	var supported []string
	var unsupported error
	for _, expr := range p.Spec.AllowPathExpressions {
		if _, _, err := parseAllowExpression(expr); err != nil {
			unsupported = errors.Join(unsupported, fmt.Errorf("%q: %w", expr, err))
			continue
		}
		supported = append(supported, expr)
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
	accounts, err := policyAccounts(ctx, r.Accounts)
	if err != nil {
		return err
	}
	desired, err := eligibleClusters(accounts, supported)
	if err != nil {
		return err
	}
	// The authorization export reaches the provider workspace because the
	// provider WorkspaceType binds it; its claims cover the labelled RBAC.
	provider, err := r.Authorization(p.Spec.APIExportRef.ClusterPath)
	if err != nil {
		return err
	}
	// The listing is empty until the cache has synced. An empty answer must not
	// revoke what an earlier run granted. A cache that has synced for only some
	// shards is not detected.
	if err := syncBindings(ctx, provider, p, desired, len(accounts) > 0); err != nil {
		return err
	}
	before := p.DeepCopy()
	p.Status.ManagedAllowExpressions = supported
	if unsupported == nil {
		meta.SetStatusCondition(&p.Status.Conditions, metav1.Condition{Type: "Reconciled", Status: metav1.ConditionTrue, Reason: "Reconciled", Message: "binding eligibility reconciled", ObservedGeneration: p.Generation})
	}
	if equality.Semantic.DeepEqual(before.Status, p.Status) {
		return unsupported
	}
	if err := c.Status().Patch(ctx, p, ctrlruntimeclient.MergeFrom(before)); err != nil {
		return err
	}
	return unsupported
}

func policyObjectName(p *apiExportPolicy) string {
	return "platform-mesh:apiexportpolicy:" + string(p.UID)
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
func syncBindings(ctx context.Context, provider ctrlruntimeclient.Client, p *apiExportPolicy, desired []string, prune bool) error {
	name := policyObjectName(p)
	labels := managedLabels()
	labels[pmauthorization.PolicyLabel] = string(p.UID)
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
	if err := provider.List(ctx, &existing, ctrlruntimeclient.MatchingLabels{pmauthorization.PolicyLabel: string(p.UID)}); err != nil {
		return err
	}
	have := map[string]*rbacv1.ClusterRoleBinding{}
	for i := range existing.Items {
		have[existing.Items[i].Name] = &existing.Items[i]
	}
	var errs []error
	for key, want := range subjects {
		bindingName := name + ":" + key
		delete(have, bindingName)
		binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: bindingName}}
		errs = append(errs, ensureRBACObject(ctx, provider, binding, func() error {
			binding.Labels = labels
			binding.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
			binding.Subjects = want
			return nil
		}))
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

// removePolicyBindings finds the managed RBAC resources by policy UID. The
// accounts matched by the policy may already be gone.
func (r *APIExportPolicyReconciler) removePolicyBindings(ctx context.Context, p *apiExportPolicy) error {
	provider, err := r.Authorization(p.Spec.APIExportRef.ClusterPath)
	if err != nil {
		return err
	}
	selector := ctrlruntimeclient.MatchingLabels{pmauthorization.PolicyLabel: string(p.UID)}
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
