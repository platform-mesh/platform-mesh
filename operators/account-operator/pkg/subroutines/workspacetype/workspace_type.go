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

	rootOrgWorkspaceTypeName      = "org"
	rootWorkspace                 = "root"
	rootAccountWorkspaceTypeName  = "account"
	rootProviderWorkspaceTypeName = "provider"
	rootOrgsWorkspaceTypeName     = "orgs"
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

	names := workspaceTypeNamesFor(instance.Name)

	// The org type comes first: the authentication configurations the
	// pm-keycloak-operator set on it are given to the other types that have
	// none, as the keycloak operator sets them only when it initializes the
	// org (a type added later, such as <org>-provider, would never get them).
	var orgAuthConfigs []kcptenancyv1alpha1.AuthenticationConfigurationReference
	for _, wst := range []struct {
		kind    string
		desired kcptenancyv1alpha1.WorkspaceType
	}{
		{"org", generateOrgWorkspaceType(names, instance.Name)},
		{"account", generateAccountWorkspaceType(names, instance.Name)},
		{"provider", generateProviderWorkspaceType(names, instance.Name)},
	} {
		authConfigs, err := w.createOrPatchWorkspaceType(ctx, orgsClusterClient, wst.desired, wst.kind, orgAuthConfigs)
		if err != nil {
			log.Error().Err(err).Str("name", wst.desired.Name).Msgf("failed to create or update %s workspace type", wst.kind)
			return subroutines.OK(), err
		}
		if wst.kind == "org" {
			orgAuthConfigs = authConfigs
		}
	}

	return subroutines.OK(), nil
}

// createOrPatchWorkspaceType writes the fields of desiredWst the operator owns
// and, when the type has no authentication configurations, sets
// inheritAuthConfigs. It returns the authentication configurations the type
// has afterwards.
func (w *WorkspaceTypeSubroutine) createOrPatchWorkspaceType(ctx context.Context, orgsClusterClient ctrlruntimeclient.Client, desiredWst kcptenancyv1alpha1.WorkspaceType, wstKind string, inheritAuthConfigs []kcptenancyv1alpha1.AuthenticationConfigurationReference) ([]kcptenancyv1alpha1.AuthenticationConfigurationReference, error) {
	wst := &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: desiredWst.Name}}
	result, err := controllerutil.CreateOrPatch(ctx, orgsClusterClient, wst, func() error {
		if wst.Labels == nil {
			wst.Labels = make(map[string]string)
		}
		maps.Copy(wst.Labels, desiredWst.Labels)

		wst.Spec.Extend = desiredWst.Spec.Extend
		wst.Spec.DefaultChildWorkspaceType = desiredWst.Spec.DefaultChildWorkspaceType
		wst.Spec.LimitAllowedParents = desiredWst.Spec.LimitAllowedParents
		wst.Spec.LimitAllowedChildren = desiredWst.Spec.LimitAllowedChildren
		if len(wst.Spec.AuthenticationConfigurations) == 0 && len(inheritAuthConfigs) > 0 {
			wst.Spec.AuthenticationConfigurations = inheritAuthConfigs
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	metrics.WorkspaceTypeOperations.WithLabelValues(string(result), wstKind).Inc()
	return wst.Spec.AuthenticationConfigurations, nil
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

	names := workspaceTypeNamesFor(instance.Name)
	for _, name := range []string{names.org, names.account, names.provider} {
		if err := orgsClusterClient.Delete(ctx, &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
			if !apierrors.IsNotFound(err) {
				log.Error().Err(err).Str("name", name).Msg("failed to delete workspace type")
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
	org, account, provider string
}

func workspaceTypeNamesFor(orgName string) workspaceTypeNames {
	return workspaceTypeNames{
		org:      util.GetWorkspaceTypeName(orgName, pmcorev1alpha1.AccountTypeOrg),
		account:  util.GetWorkspaceTypeName(orgName, pmcorev1alpha1.AccountTypeAccount),
		provider: util.GetWorkspaceTypeName(orgName, pmcorev1alpha1.AccountTypeProvider),
	}
}

func orgsTypeReference(name string) kcptenancyv1alpha1.WorkspaceTypeReference {
	return kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(name), Path: util.OrgsWorkspacePath}
}

func rootTypeReference(name string) kcptenancyv1alpha1.WorkspaceTypeReference {
	return kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(name), Path: rootWorkspace}
}

// accountChildren are the types of the Accounts an organization or an
// account can have.
func accountChildren(names workspaceTypeNames) *kcptenancyv1alpha1.WorkspaceTypeSelector {
	return &kcptenancyv1alpha1.WorkspaceTypeSelector{
		Types: []kcptenancyv1alpha1.WorkspaceTypeReference{
			orgsTypeReference(names.account),
			orgsTypeReference(names.provider),
		},
	}
}

func generateOrgWorkspaceType(names workspaceTypeNames, orgName string) kcptenancyv1alpha1.WorkspaceType {
	defaultChild := orgsTypeReference(names.account)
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
			LimitAllowedChildren: accountChildren(names),
		},
	}
}

func generateAccountWorkspaceType(names workspaceTypeNames, orgName string) kcptenancyv1alpha1.WorkspaceType {
	defaultChild := orgsTypeReference(names.account)
	return kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: names.account, Labels: map[string]string{"core.platform-mesh.io/org": orgName}},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			Extend: kcptenancyv1alpha1.WorkspaceTypeExtension{
				With: []kcptenancyv1alpha1.WorkspaceTypeReference{rootTypeReference(rootAccountWorkspaceTypeName)},
			},
			DefaultChildWorkspaceType: &defaultChild,
			LimitAllowedParents: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{
					orgsTypeReference(names.org),
					orgsTypeReference(names.account),
				},
			},
			LimitAllowedChildren: accountChildren(names),
		},
	}
}

// generateProviderWorkspaceType returns the type of the provider Accounts of
// the organization. It extends root:provider only: the bindings of a provider
// and the initializers the components add to it, none of an account's
// bindings. Provider Accounts are leaves: they cannot have child workspaces.
func generateProviderWorkspaceType(names workspaceTypeNames, orgName string) kcptenancyv1alpha1.WorkspaceType {
	return kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: names.provider, Labels: map[string]string{"core.platform-mesh.io/org": orgName}},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			Extend: kcptenancyv1alpha1.WorkspaceTypeExtension{
				With: []kcptenancyv1alpha1.WorkspaceTypeReference{
					rootTypeReference(rootProviderWorkspaceTypeName),
				},
			},
			LimitAllowedParents: &kcptenancyv1alpha1.WorkspaceTypeSelector{
				Types: []kcptenancyv1alpha1.WorkspaceTypeReference{
					orgsTypeReference(names.org),
					orgsTypeReference(names.account),
				},
			},
			LimitAllowedChildren: &kcptenancyv1alpha1.WorkspaceTypeSelector{None: true},
		},
	}
}
