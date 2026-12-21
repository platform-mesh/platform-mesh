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
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"
	"go.platform-mesh.io/subroutines"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func (r *DeploymentSubroutine) recordAuthorizationBackend(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh) error {
	backend := instance.AuthorizationBackend()
	existing := len(instance.Status.KcpWorkspaces) > 0
	if existing {
		cfg, err := buildKubeconfig(ctx, r.clientRuntime, getExternalKcpHost(instance, r.cfgOperator))
		if err != nil {
			return err
		}
		root, err := (&Helper{}).NewKcpClient(cfg, "root")
		if err != nil {
			return err
		}
		var orgType kcptenancyv1alpha1.WorkspaceType
		if err := root.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "org"}, &orgType); err != nil {
			return fmt.Errorf("determining installed authorization backend: %w", err)
		}
		installed := backendOfOrganizationType(&orgType)
		if installed != backend {
			return fmt.Errorf("the installed authorization backend is %s, requested %s", installed, backend)
		}
	}
	instance.Status.Authorization = &pmcorev1alpha1.AuthorizationStatus{
		Backend:  backend,
		Existing: existing,
		Phase:    pmcorev1alpha1.AuthorizationPreparing,
	}
	return nil
}

func backendOfOrganizationType(workspaceType *kcptenancyv1alpha1.WorkspaceType) pmauthorization.Backend {
	for _, ref := range workspaceType.Spec.Extend.With {
		if ref.Name == "openfga" || ref.Name == "security" {
			return pmauthorization.BackendOpenFGA
		}
	}
	return pmauthorization.BackendKube
}

const (
	inventoryKey   = "workspaces.json"
	accountUIDsKey = "account-uids.json"
)

func authorizationInventoryName(instance *pmcorev1alpha1.PlatformMesh) string {
	return instance.Name + "-authorization-migration"
}

func (r *DeploymentSubroutine) advanceAuthorizationRollout(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh) (result subroutines.Result, err error) {
	status := instance.Status.Authorization
	if status == nil || status.Phase == pmcorev1alpha1.AuthorizationActive {
		return subroutines.OK(), nil
	}
	pending := subroutines.Pending(DefaultRequeueInterval, fmt.Sprintf("authorization rollout is %s", status.Phase))
	defer func() {
		if status.Phase == pmcorev1alpha1.AuthorizationActive {
			return
		}
		if instance.AuthorizationBindingsReady() {
			return
		}
		condition := metav1.Condition{
			Type: pmcorev1alpha1.AuthorizationBindingsMigrated, Status: metav1.ConditionFalse,
			ObservedGeneration: instance.Generation, Reason: string(status.Phase), Message: result.Message(),
		}
		if err != nil {
			condition.Message = err.Error()
		}
		meta.SetStatusCondition(&instance.Status.Conditions, condition)
	}()

	switch status.Phase {
	case pmcorev1alpha1.AuthorizationPreparing:
		if len(instance.Status.KcpWorkspaces) == 0 {
			return pending, nil
		}
		for _, name := range []string{"authorization-controller-kubeconfig", "authorization-controller-read-kubeconfig"} {
			var secret corev1.Secret
			err := r.clientRuntime.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: r.cfgOperator.KCP.Namespace, Name: name}, &secret)
			if apierrors.IsNotFound(err) {
				return pending, nil
			}
			if err != nil {
				return pending, err
			}
		}
		if !status.Existing {
			r.activateAuthorizationBindings(instance)
			return pending, nil
		}
		// Let existing work finish while the old lifecycle writers still run.
		inventory, err := r.loadAuthorizationInventory(ctx, instance)
		if err != nil {
			return subroutines.Pending(DefaultRequeueInterval, err.Error()), nil
		}
		system, err := r.accountAdmissionClient(ctx, instance)
		if err != nil {
			return pending, err
		}
		fenced, err := observeAccountFence(ctx, system, instance, inventory, time.Now())
		if err != nil {
			return subroutines.Pending(DefaultRequeueInterval, err.Error()), nil
		}
		if !fenced {
			return subroutines.Pending(DefaultRequeueInterval, "waiting for in-flight Account requests to drain"), nil
		}
		status.Phase = pmcorev1alpha1.AuthorizationQuiescing

	case pmcorev1alpha1.AuthorizationQuiescing:
		drained, err := r.authorizationWritersDrained(ctx, instance)
		if err != nil || !drained {
			return pending, err
		}
		inventory, err := r.loadAuthorizationInventory(ctx, instance)
		if err != nil {
			return pending, err
		}
		if status.Backend == pmauthorization.BackendKube || len(inventory.accounts) == 0 {
			if err := inventory.handoffCreators(ctx, status.Backend); err != nil {
				return pending, err
			}
			r.activateAuthorizationBindings(instance)
			return pending, nil
		}
		if err := r.storeAuthorizationInventory(ctx, instance, inventory); err != nil {
			return pending, err
		}
		status.Phase = pmcorev1alpha1.AuthorizationImporting

	case pmcorev1alpha1.AuthorizationImporting:
		drained, err := r.authorizationWritersDrained(ctx, instance)
		if err != nil || !drained {
			return pending, err
		}
		var job batchv1.Job
		err = r.clientRuntime.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: instance.Namespace, Name: "authorization-controller-migration"}, &job)
		if apierrors.IsNotFound(err) {
			return pending, nil
		}
		if err != nil {
			return pending, err
		}
		if job.Labels["authorization.platform-mesh.io/migration-owner"] != string(instance.UID) {
			return pending, fmt.Errorf("authorization import Job belongs to a different PlatformMesh")
		}
		for _, condition := range job.Status.Conditions {
			switch {
			case condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue:
				return pending, fmt.Errorf("authorization import Job failed: %s", condition.Message)
			case condition.Type == batchv1.JobComplete && condition.Status == corev1.ConditionTrue:
				inventory, err := r.loadAuthorizationInventory(ctx, instance)
				if err != nil {
					return pending, err
				}
				if err := r.storeAuthorizationInventory(ctx, instance, inventory); err != nil {
					return pending, err
				}
				if err := inventory.handoffCreators(ctx, status.Backend); err != nil {
					return pending, err
				}
				r.activateAuthorizationBindings(instance)
			}
		}

	case pmcorev1alpha1.AuthorizationActivating:
		var controller appsv1.Deployment
		err := r.clientRuntime.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: instance.Namespace, Name: "authorization-controller"}, &controller)
		if apierrors.IsNotFound(err) {
			return pending, nil
		}
		if err != nil {
			return pending, err
		}
		if controller.Status.ObservedGeneration >= controller.Generation && controller.Status.AvailableReplicas > 0 {
			if status.Existing {
				if err := r.removeAccountFence(ctx, instance); err != nil {
					return pending, err
				}
			}
			status.Phase = pmcorev1alpha1.AuthorizationActive
		}
	default:
		return pending, fmt.Errorf("unknown authorization rollout phase %q", status.Phase)
	}
	return pending, nil
}

func (r *DeploymentSubroutine) activateAuthorizationBindings(instance *pmcorev1alpha1.PlatformMesh) {
	instance.Status.Authorization.Phase = pmcorev1alpha1.AuthorizationActivating
	meta.SetStatusCondition(&instance.Status.Conditions, metav1.Condition{
		Type: pmcorev1alpha1.AuthorizationBindingsMigrated, Status: metav1.ConditionTrue,
		ObservedGeneration: instance.Generation, Reason: "Verified", Message: "Authorization bindings are ready",
	})
}

// Check the observed generation and the actual pods, including terminating pods.
// A deployment scaled to zero may still have an old writer in flight.
func (r *DeploymentSubroutine) authorizationWritersDrained(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh) (bool, error) {
	services := instance.Spec.Services
	enabled := func(service *pmcorev1alpha1.ServiceConfiguration) bool {
		return service != nil && service.Enabled
	}
	var iam, account bool
	if services != nil {
		iam = enabled(services.IAMService)
		account = enabled(services.AccountOperator)
	}
	for _, writer := range []struct {
		name, label string
		expected    bool
	}{
		{"iam-service", "app", iam},
		{"account-operator", "app", account},
		// Roles may share the main Deployment, run in separate Deployments,
		// or be disabled. Check every possible writer, including old pods
		// whose Deployment was removed during the upgrade.
		{"pm-openfga-operator", "app", false},
		{"pm-openfga-operator-controller", "service", false},
		{"pm-openfga-operator-initializer", "service", false},
		{"pm-openfga-operator-terminator", "service", false},
		{"pm-openfga-operator-generator", "service", false},
		{"pm-openfga-operator-system", "service", false},
	} {
		name := writer.name
		var deployment appsv1.Deployment
		err := r.clientRuntime.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: instance.Namespace, Name: name}, &deployment)
		if err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
		selectorSpec := deployment.Spec.Selector
		webhooksOnly := writer.name == string(pmcorev1alpha1.AccountOperator) &&
			hasContainerArgument(deployment.Spec.Template.Spec.Containers, "--webhooks-enabled")
		if apierrors.IsNotFound(err) {
			if writer.expected {
				return false, nil
			}
			// A release that was disabled in the upgrade may already have
			// lost its Deployment while old pods still terminate.
			selectorSpec = &metav1.LabelSelector{MatchLabels: map[string]string{writer.label: name}}
		} else {
			if deployment.Status.ObservedGeneration < deployment.Generation {
				return false, nil
			}
			if webhooksOnly {
				// Account patches in the handoff still go through admission.
				if deployment.Status.AvailableReplicas == 0 ||
					!hasContainerArgument(deployment.Spec.Template.Spec.Containers, "--migration-webhooks-only") {
					return false, nil
				}
			} else if ptr.Deref(deployment.Spec.Replicas, 1) != 0 || deployment.Status.Replicas != 0 {
				return false, nil
			}
		}
		selector, err := metav1.LabelSelectorAsSelector(selectorSpec)
		if err != nil {
			return false, err
		}
		var pods corev1.PodList
		if err := r.clientRuntime.List(ctx, &pods, ctrlruntimeclient.InNamespace(instance.Namespace), ctrlruntimeclient.MatchingLabelsSelector{Selector: selector}); err != nil {
			return false, err
		}
		for _, pod := range pods.Items {
			if !webhooksOnly || !hasContainerArgument(pod.Spec.Containers, "--migration-webhooks-only") {
				return false, nil
			}
		}
	}
	return true, nil
}

func hasContainerArgument(containers []corev1.Container, argument string) bool {
	return slices.ContainsFunc(containers, func(container corev1.Container) bool {
		return slices.Contains(container.Args, argument)
	})
}

type migrationAccount struct {
	parent  ctrlruntimeclient.Client
	child   ctrlruntimeclient.Client
	account *pmcorev1alpha1.Account
	info    pmcorev1alpha1.AccountLocation
	storeID string
}

type authorizationInventory struct {
	orgs     ctrlruntimeclient.Client
	accounts []migrationAccount
	strict   bool
}

func (r *DeploymentSubroutine) loadAuthorizationInventory(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh) (*authorizationInventory, error) {
	cfg, err := buildKubeconfig(ctx, r.clientRuntime, getExternalKcpHost(instance, r.cfgOperator))
	if err != nil {
		return nil, err
	}
	helper := &Helper{}
	orgs, err := helper.NewKcpClient(rest.CopyConfig(cfg), "root:orgs")
	if err != nil {
		return nil, err
	}
	inventory := &authorizationInventory{orgs: orgs, strict: instance.Status.Authorization.Phase == pmcorev1alpha1.AuthorizationPreparing}
	if err := inventory.collect(ctx, helper, cfg, orgs, instance.Status.Authorization.Backend == pmauthorization.BackendOpenFGA, migrationOrganization{}); err != nil {
		return nil, err
	}
	return inventory, nil
}

type migrationOrganization struct {
	name    string
	storeID string
}

func (i *authorizationInventory) collect(ctx context.Context, helper KcpHelper, cfg *rest.Config, parent ctrlruntimeclient.Client, requireStore bool, organization migrationOrganization) error {
	var accounts pmcorev1alpha1.AccountList
	if err := parent.List(ctx, &accounts); err != nil {
		return err
	}
	for index := range accounts.Items {
		account := &accounts.Items[index]
		if !account.DeletionTimestamp.IsZero() {
			return fmt.Errorf("waiting for account %q to finish deleting before migration", account.Name)
		}
		var workspace kcptenancyv1alpha1.Workspace
		if err := parent.Get(ctx, ctrlruntimeclient.ObjectKey{Name: account.Name}, &workspace); err != nil {
			if !i.strict && apierrors.IsNotFound(err) && len(account.Finalizers) == 0 &&
				len(account.Status.Conditions) == 0 && account.Status.ObservedGeneration == 0 {
				// Requests admitted while lifecycle writers are paused have
				// no workspace or legacy role assignments. The account operator can
				// finish provisioning them after activation.
				continue
			}
			return fmt.Errorf("resolving the workspace of %s: %w", account.Name, err)
		}
		if workspace.Spec.Cluster == "" || workspace.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady {
			return fmt.Errorf("workspace for account %q is still initializing", account.Name)
		}
		child, err := helper.NewKcpClient(rest.CopyConfig(cfg), workspace.Spec.Cluster)
		if err != nil {
			return err
		}
		var info pmcorev1alpha1.AccountInfo
		if err := child.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "account"}, &info); err != nil {
			return err
		}
		if info.Spec.Account.GeneratedClusterId != workspace.Spec.Cluster || info.Spec.Account.Name != account.Name ||
			info.Spec.Account.OriginClusterId == "" || info.Spec.Account.Type != account.Spec.Type {
			return fmt.Errorf("workspace %s does not identify account %q", workspace.Spec.Cluster, account.Name)
		}
		org := organization
		if requireStore {
			if org.name == "" {
				var store pmopenfgav1alpha1.Store
				if err := i.orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: account.Name}, &store); err != nil {
					return fmt.Errorf("resolving the OpenFGA store of %s: %w", account.Name, err)
				}
				if !store.DeletionTimestamp.IsZero() || store.Status.StoreID == "" {
					return fmt.Errorf("organization %q has no active OpenFGA store yet", account.Name)
				}
				org = migrationOrganization{name: account.Name, storeID: store.Status.StoreID}
			}
			if info.Spec.Organization.Name != org.name {
				return fmt.Errorf("account %q has an unexpected organization", account.Name)
			}
			// Older initializers did not populate this field. Pin it to the
			// Store of the organization that owns the account tree.
			if info.Spec.FGA.Store.Id != org.storeID {
				before := info.DeepCopy()
				info.Spec.FGA.Store.Id = org.storeID
				patch := ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})
				if err := child.Patch(ctx, &info, patch); err != nil {
					return fmt.Errorf("publishing the store ID for account %s: %w", account.Name, err)
				}
			}
		}
		i.accounts = append(i.accounts, migrationAccount{parent: parent, child: child, account: account, info: info.Spec.Account, storeID: org.storeID})
		if err := i.collect(ctx, helper, cfg, child, requireStore, org); err != nil {
			return err
		}
	}
	return nil
}

func (r *DeploymentSubroutine) storeAuthorizationInventory(ctx context.Context, instance *pmcorev1alpha1.PlatformMesh, inventory *authorizationInventory) error {
	workspaces := make([]pmauthorization.LegacyWorkspace, 0, len(inventory.accounts))
	accountUIDs := make(map[string]string, len(inventory.accounts))
	for _, item := range inventory.accounts {
		cluster := item.info.GeneratedClusterId
		if _, ok := accountUIDs[cluster]; ok {
			return fmt.Errorf("duplicate cluster %s in the authorization migration inventory", cluster)
		}
		workspaces = append(workspaces, pmauthorization.LegacyWorkspace{
			Cluster: cluster, Origin: item.info.OriginClusterId, Name: item.info.Name, StoreID: item.storeID,
		})
		accountUIDs[cluster] = string(item.account.UID)
	}
	slices.SortFunc(workspaces, func(a, b pmauthorization.LegacyWorkspace) int {
		return strings.Compare(a.Cluster, b.Cluster)
	})
	data, err := json.Marshal(workspaces)
	if err != nil {
		return err
	}
	uids, err := json.Marshal(accountUIDs)
	if err != nil {
		return err
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: instance.Namespace, Name: authorizationInventoryName(instance),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: pmcorev1alpha1.SchemeGroupVersion.String(), Kind: "PlatformMesh", Name: instance.Name, UID: instance.UID,
			}},
		},
		Immutable: ptr.To(true),
		Data:      map[string]string{inventoryKey: string(data), accountUIDsKey: string(uids)},
	}
	if err := r.clientRuntime.Create(ctx, cm); err == nil {
		return nil
	} else if !apierrors.IsAlreadyExists(err) {
		return err
	}
	var existing corev1.ConfigMap
	if err := r.clientRuntime.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(cm), &existing); err != nil {
		return err
	}
	owned := slices.ContainsFunc(existing.OwnerReferences, func(ref metav1.OwnerReference) bool { return ref.UID == instance.UID })
	if !owned || !ptr.Deref(existing.Immutable, false) ||
		existing.Data[inventoryKey] != string(data) || existing.Data[accountUIDsKey] != string(uids) {
		return fmt.Errorf("authorization workspace inventory changed during migration")
	}
	return nil
}

func (i *authorizationInventory) handoffCreators(ctx context.Context, backend pmauthorization.Backend) error {
	if backend == pmauthorization.BackendOpenFGA && len(i.accounts) > 0 {
		if err := i.releaseCreatorTuples(ctx); err != nil {
			return err
		}
	}
	for _, item := range i.accounts {
		account := item.account
		if account.Annotations[pmauthorization.CreatorPublishedAnnotation] == "true" {
			continue
		}
		patch := ctrlruntimeclient.MergeFromWithOptions(account.DeepCopy(), ctrlruntimeclient.MergeFromWithOptimisticLock{})
		if account.Annotations == nil {
			account.Annotations = map[string]string{}
		}
		account.Annotations[pmauthorization.CreatorPublishedAnnotation] = "true"
		if err := item.parent.Patch(ctx, account, patch); err != nil {
			return fmt.Errorf("recording creator publication for %s: %w", account.Name, err)
		}
	}
	return nil
}

func (i *authorizationInventory) releaseCreatorTuples(ctx context.Context) error {
	byStore := make(map[string]map[pmopenfgav1alpha1.Tuple]bool)
	for _, item := range i.accounts {
		if item.info.Type != pmcorev1alpha1.AccountTypeOrg || item.account.Spec.Creator == nil {
			continue
		}
		const accountType = "core_platform-mesh_io_account"
		id := item.info.OriginClusterId + "/" + item.info.Name
		role := "role:" + accountType + "/" + id + "/owner"
		user := "user:" + strings.ReplaceAll(*item.account.Spec.Creator, ":", ".")
		byStore[item.storeID] = map[pmopenfgav1alpha1.Tuple]bool{
			{User: user, Relation: "assignee", Object: role}:                              true,
			{User: role + "#assignee", Relation: "owner", Object: accountType + ":" + id}: true,
		}
	}
	var stores pmopenfgav1alpha1.StoreList
	if err := i.orgs.List(ctx, &stores); err != nil {
		return err
	}
	for index := range stores.Items {
		store := &stores.Items[index]
		keys, ok := byStore[store.Status.StoreID]
		if !ok {
			continue
		}
		if err := forgetManagedCreatorTuples(ctx, i.orgs, store, keys); err != nil {
			return err
		}
		delete(byStore, store.Status.StoreID)
	}
	if len(byStore) > 0 {
		return fmt.Errorf("some migrated organizations have no matching Store")
	}
	return nil
}

// Remove the ownership record before changing spec. A restart of the Store
// reconciler after a successful handoff must never delete the live grant.
func forgetManagedCreatorTuples(ctx context.Context, c ctrlruntimeclient.Client, store *pmopenfgav1alpha1.Store, keys map[pmopenfgav1alpha1.Tuple]bool) error {
	before := store.DeepCopy()
	store.Status.ManagedTuples = slices.DeleteFunc(store.Status.ManagedTuples, func(tuple pmopenfgav1alpha1.Tuple) bool { return keys[tuple] })
	if !slices.Equal(store.Status.ManagedTuples, before.Status.ManagedTuples) {
		patch := ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})
		if err := c.Status().Patch(ctx, store, patch); err != nil {
			return fmt.Errorf("releasing creator tuple ownership for %s: %w", store.Name, err)
		}
	}
	before = store.DeepCopy()
	store.Spec.Tuples = slices.DeleteFunc(store.Spec.Tuples, func(tuple pmopenfgav1alpha1.Tuple) bool { return keys[tuple] })
	if slices.Equal(store.Spec.Tuples, before.Spec.Tuples) {
		return nil
	}
	patch := ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})
	return c.Patch(ctx, store, patch)
}
