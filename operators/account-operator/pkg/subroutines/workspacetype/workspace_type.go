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

package workspacetype

import (
	"context"
	"errors"
	"maps"

	"go.platform-mesh.io/account-operator/internal/metrics"
	"go.platform-mesh.io/account-operator/pkg/subroutines/util"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/apis/static-assets/accountkinds"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

var _ subroutines.Processor = (*WorkspaceTypeSubroutine)(nil)
var _ subroutines.Finalizer = (*WorkspaceTypeSubroutine)(nil)

const (
	SubroutineName      = "WorkspaceTypeSubroutine"
	SubroutineFinalizer = "workspacetype.core.platform-mesh.io/finalizer"

	rootOrgWorkspaceTypeName     = "org"
	rootWorkspace                = "root"
	rootAccountWorkspaceTypeName = "account"
	rootOrgsWorkspaceTypeName    = "orgs"
)

type WorkspaceTypeSubroutine struct {
	mgr mcmanager.Manager
}

func New(mgr mcmanager.Manager) *WorkspaceTypeSubroutine {
	return &WorkspaceTypeSubroutine{
		mgr: mgr,
	}
}

func (w *WorkspaceTypeSubroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	instance := obj.(*pmcorev1alpha1.Account)
	log := logger.LoadLoggerFromContext(ctx)

	if instance.Spec.Type != pmcorev1alpha1.AccountTypeOrg {
		return subroutines.OK(), nil
	}

	// Organization Accounts live alongside their WorkspaceTypes. Use the
	// engaged cluster from the request; path aliases are only best effort.
	orgsCluster, err := w.mgr.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), err
	}
	if err := util.CheckOrgPlacement(ctx, orgsCluster.GetAPIReader()); err != nil {
		return subroutines.OK(), err
	}
	orgsClusterClient := orgsCluster.GetClient()

	for _, wst := range desiredWorkspaceTypes(instance.Name) {
		if err := w.createOrPatchWorkspaceType(ctx, orgsClusterClient, wst.desired, wst.kind); err != nil {
			log.Error().Err(err).Str("name", wst.desired.Name).Msgf("failed to create or update %s workspace type", wst.kind)
			return subroutines.OK(), err
		}
	}

	return subroutines.OK(), nil
}

type workspaceTypeOfKind struct {
	kind    string
	desired kcptenancyv1alpha1.WorkspaceType
}

// desiredWorkspaceTypes are the WorkspaceTypes of the organization: the flat
// one every new workspace of the organization is of, and the ones of the
// workspaces created before it, which stay referenced by them.
func desiredWorkspaceTypes(orgName string) []workspaceTypeOfKind {
	names := namesFor(orgName)
	return []workspaceTypeOfKind{
		{"workspace", generateFlatWorkspaceType(names, orgName)},
		{"org", generateOrgWorkspaceType(names, orgName)},
		{"account", generateAccountWorkspaceType(names, orgName)},
	}
}

func (w *WorkspaceTypeSubroutine) createOrPatchWorkspaceType(ctx context.Context, orgsClusterClient ctrlruntimeclient.Client, desiredWst kcptenancyv1alpha1.WorkspaceType, wstKind string) error {
	wst := &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: desiredWst.Name}}
	result, err := controllerutil.CreateOrPatch(ctx, orgsClusterClient, wst, func() error {
		if wst.Labels == nil {
			wst.Labels = make(map[string]string)
		}
		maps.Copy(wst.Labels, desiredWst.Labels)

		wst.Spec.Extend = desiredWst.Spec.Extend
		wst.Spec.DefaultAPIBindings = desiredWst.Spec.DefaultAPIBindings
		wst.Spec.DefaultChildWorkspaceType = desiredWst.Spec.DefaultChildWorkspaceType
		wst.Spec.LimitAllowedParents = desiredWst.Spec.LimitAllowedParents
		wst.Spec.LimitAllowedChildren = desiredWst.Spec.LimitAllowedChildren
		return nil
	})
	if err != nil {
		return err
	}
	metrics.WorkspaceTypeOperations.WithLabelValues(string(result), wstKind).Inc()
	return nil
}

func (w *WorkspaceTypeSubroutine) Finalize(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	instance := obj.(*pmcorev1alpha1.Account)
	log := logger.LoadLoggerFromContext(ctx)
	if instance.Spec.Type != pmcorev1alpha1.AccountTypeOrg {
		return subroutines.OK(), nil
	}

	orgsCluster, err := w.mgr.ClusterFromContext(ctx)
	if err != nil {
		return subroutines.OK(), err
	}
	if err := util.CheckOrgPlacement(ctx, orgsCluster.GetAPIReader()); err != nil {
		if errors.Is(err, util.ErrOutsideOrgsWorkspace) {
			return subroutines.OK(), nil
		}
		return subroutines.OK(), err
	}
	orgsClusterClient := orgsCluster.GetClient()

	for _, wst := range desiredWorkspaceTypes(instance.Name) {
		if err := orgsClusterClient.Delete(ctx, &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: wst.desired.Name}}); err != nil {
			if !apierrors.IsNotFound(err) {
				log.Error().Err(err).Str("name", wst.desired.Name).Msgf("failed to delete %s workspace type", wst.kind)
				return subroutines.OK(), err
			}
		}
	}

	return subroutines.OK(), nil
}

func (w *WorkspaceTypeSubroutine) GetName() string {
	return SubroutineName
}

func (w *WorkspaceTypeSubroutine) Finalizers(obj ctrlruntimeclient.Object) []string {
	account := obj.(*pmcorev1alpha1.Account)
	if account.Spec.Type != pmcorev1alpha1.AccountTypeOrg {
		return []string{}
	}

	return []string{SubroutineFinalizer}
}

// workspaceTypeNames are the names of the WorkspaceTypes of an organization.
type workspaceTypeNames struct {
	flat, org, account string
}

func namesFor(orgName string) workspaceTypeNames {
	return workspaceTypeNames{
		flat:    util.FlatWorkspaceTypeName(orgName),
		org:     util.GetWorkspaceTypeName(orgName, pmcorev1alpha1.AccountTypeOrg),
		account: util.GetWorkspaceTypeName(orgName, pmcorev1alpha1.AccountTypeAccount),
	}
}

func orgsTypeReference(name string) kcptenancyv1alpha1.WorkspaceTypeReference {
	return kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(name), Path: util.OrgsWorkspacePath}
}

func rootTypeReference(name string) kcptenancyv1alpha1.WorkspaceTypeReference {
	return kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(name), Path: rootWorkspace}
}

// generateFlatWorkspaceType returns the type of every workspace of the
// organization created from now on, the organization's own included. It
// extends nothing and binds only core.platform-mesh.io, through which the
// operator reaches the workspace and binds the exports of the Account's kind
// (accountkinds). Its one job besides is to carry the organization's
// authentication configurations, which the pm-keycloak-operator sets on the
// types with the organization's label. What an Account may hold is checked
// against its kind; the type only keeps workspaces of other organizations
// out.
func generateFlatWorkspaceType(names workspaceTypeNames, orgName string) kcptenancyv1alpha1.WorkspaceType {
	return kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: names.flat, Labels: map[string]string{"core.platform-mesh.io/org": orgName}},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			DefaultAPIBindings: []kcptenancyv1alpha1.APIExportReference{
				{Export: accountkinds.Core.Export, Path: accountkinds.Core.Path},
			},
			LimitAllowedChildren: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{orgsTypeReference(names.flat)},
			},
		},
	}
}

// generateOrgWorkspaceType is the type of the organization workspaces created
// before the flat type. They hold workspaces of either.
func generateOrgWorkspaceType(names workspaceTypeNames, orgName string) kcptenancyv1alpha1.WorkspaceType {
	defaultChild := orgsTypeReference(names.flat)
	return kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: names.org, Labels: map[string]string{"core.platform-mesh.io/org": orgName}},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			Extend: kcptenancyv1alpha1.WorkspaceTypeExtension{
				With: []kcptenancyv1alpha1.WorkspaceTypeReference{rootTypeReference(rootOrgWorkspaceTypeName)},
			},
			DefaultChildWorkspaceType: &defaultChild,
			LimitAllowedParents: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{rootTypeReference(rootOrgsWorkspaceTypeName)},
			},
			LimitAllowedChildren: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{orgsTypeReference(names.account), orgsTypeReference(names.flat)},
			},
		},
	}
}

// generateAccountWorkspaceType is the type of the account workspaces created
// before the flat type. They hold workspaces of either.
func generateAccountWorkspaceType(names workspaceTypeNames, orgName string) kcptenancyv1alpha1.WorkspaceType {
	defaultChild := orgsTypeReference(names.flat)
	return kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: names.account, Labels: map[string]string{"core.platform-mesh.io/org": orgName}},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			Extend: kcptenancyv1alpha1.WorkspaceTypeExtension{
				With: []kcptenancyv1alpha1.WorkspaceTypeReference{rootTypeReference(rootAccountWorkspaceTypeName)},
			},
			DefaultChildWorkspaceType: &defaultChild,
			LimitAllowedParents: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{orgsTypeReference(names.org), orgsTypeReference(names.account)},
			},
			LimitAllowedChildren: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{orgsTypeReference(names.account), orgsTypeReference(names.flat)},
			},
		},
	}
}
