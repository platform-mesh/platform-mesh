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

package migrate

import (
	"context"
	"fmt"
	"slices"
	"strings"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmopenfgav1alpha1 "go.platform-mesh.io/apis/openfga/v1alpha1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

type migrationAccount struct {
	parent  ctrlruntimeclient.Client
	child   ctrlruntimeclient.Client
	account *pmcorev1alpha1.Account
	info    pmcorev1alpha1.AccountLocation
	storeID string
}

type authorizationInventory struct {
	expected map[string]roleKeys
	readOnly bool
	orgs     ctrlruntimeclient.Client
	accounts []migrationAccount
}

type migrationOrganization struct {
	name    string
	storeID string
}

func (i *authorizationInventory) collect(ctx context.Context, clientFor func(string) (ctrlruntimeclient.Client, error), parent ctrlruntimeclient.Client, requireStore bool, organization migrationOrganization) error {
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
			return fmt.Errorf("resolving the workspace of %s: %w", account.Name, err)
		}
		if workspace.Spec.Cluster == "" || workspace.Status.Phase != kcpcorev1alpha1.LogicalClusterPhaseReady {
			return fmt.Errorf("workspace for account %q is still initializing", account.Name)
		}
		child, err := clientFor(workspace.Spec.Cluster)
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
				if i.readOnly {
					return fmt.Errorf("workspace %s has a changed store ID", workspace.Spec.Cluster)
				}
				before := info.DeepCopy()
				info.Spec.FGA.Store.Id = org.storeID
				patch := ctrlruntimeclient.MergeFromWithOptions(before, ctrlruntimeclient.MergeFromWithOptimisticLock{})
				if err := child.Patch(ctx, &info, patch); err != nil {
					return fmt.Errorf("publishing the store ID for account %s: %w", account.Name, err)
				}
			}
		}
		i.accounts = append(i.accounts, migrationAccount{parent: parent, child: child, account: account, info: info.Spec.Account, storeID: org.storeID})
		if err := i.collect(ctx, clientFor, child, requireStore, org); err != nil {
			return err
		}
	}
	return nil
}

func (i *authorizationInventory) markCreators(ctx context.Context) error {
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
