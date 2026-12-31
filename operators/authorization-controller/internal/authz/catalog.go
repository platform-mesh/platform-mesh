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
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	pmauthorization "go.platform-mesh.io/apis/authorization"
	pmprovidersv1alpha1 "go.platform-mesh.io/apis/providers/v1alpha1"

	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

const (
	owner  = pmauthorization.Owner
	member = pmauthorization.Member
)

// roleCatalog holds the RBAC rules of both roles in one account workspace.
type roleCatalog struct {
	Rules          map[string][]rbacv1.PolicyRule
	NamespaceRules map[string][]rbacv1.PolicyRule
	// NotExpressible lists the permissions whose ProviderPermissions expression
	// is not made of role names. Neither role gets them: RBAC cannot evaluate
	// relations, and granting more than OpenFGA would is not an option.
	NotExpressible []string
}

// coreRules mirror what the model of pm-openfga-operator allows inside the
// account workspace: the account type of its core module
// (apis/static-assets/components/pm-openfga-operator/coremodule.fga) and the
// types it generates for resources every workspace serves. Owner includes
// everything member has, and both reach into every namespace, as in the model.
//
// The model also lets owners write ClusterRoles, Roles and RoleBindings. RBAC
// does not: these are what the roles themselves are made of.
func coreRules() map[string][]rbacv1.PolicyRule {
	read := []string{"get", "list", "watch"}
	memberRules := []rbacv1.PolicyRule{
		// kcp workspace access and the reviews clients issue about themselves.
		{NonResourceURLs: []string{"/api", "/api/*", "/apis", "/apis/*", "/openapi/*", "/version"}, Verbs: []string{"get"}},
		{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"selfsubjectaccessreviews"}, Verbs: []string{"create"}},
		// create/list/watch_core_platform-mesh_io_accounts: member. Getting or
		// changing a child account needs a role on that child, which owner has
		// by inheritance.
		{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"create", "list", "watch"}},
		{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accountinfos"}, Verbs: []string{"get", "list", "watch", "create"}},
		{APIGroups: []string{"core.kcp.io"}, Resources: []string{"logicalclusters"}, Verbs: read},
		{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterrolebindings"}, Verbs: read},
		{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"rolebindings"}, Verbs: []string{"get_iam_roles", "get_iam_users"}},
		{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles", "roles", "rolebindings"}, Verbs: read},
		{APIGroups: []string{""}, Resources: []string{"namespaces"}, Verbs: memberVerbs},
		{APIGroups: []string{""}, Resources: namespaceContents, Verbs: memberVerbs},
		// Which exports a workspace may bind is up to the provider's APIExportPolicies.
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: memberVerbs},
		// iam-service authorizes its GraphQL operations with these custom verbs.
		{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"get_iam_roles", "get_iam_users"}},
	}
	ownerRules := append(slices.Clone(memberRules),
		rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"namespaces"}, Verbs: ownerVerbs},
		rbacv1.PolicyRule{APIGroups: []string{""}, Resources: namespaceContents, Verbs: ownerVerbs},
		rbacv1.PolicyRule{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: ownerVerbs},
		rbacv1.PolicyRule{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"rolebindings"}, Verbs: []string{"manage_iam_roles"}},
		rbacv1.PolicyRule{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterrolebindings"}, Verbs: []string{"create", "update", "patch", "delete"}},
		rbacv1.PolicyRule{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles"}, ResourceNames: []string{pmauthorization.RoleName(owner), pmauthorization.RoleName(member)}, Verbs: []string{"bind"}},
		rbacv1.PolicyRule{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"get", "update", "patch", "delete"}},
		rbacv1.PolicyRule{APIGroups: []string{"core.platform-mesh.io"}, Resources: []string{"accounts"}, Verbs: []string{"manage_iam_roles"}},
	)
	return map[string][]rbacv1.PolicyRule{member: memberRules, owner: ownerRules}
}

// verbDefaults are the generated model's defaults per verb
// (authorization_model_generation.go): creating needs owner, everything else
// member.
var verbDefaults = []struct {
	verb, def string
	override  func(pmprovidersv1alpha1.DefaultPermissions) string
}{
	{"create", owner, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.Create }},
	{"get", member, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.Get }},
	{"list", member, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.List }},
	{"watch", member, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.Watch }},
	{"update", member, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.Update }},
	{"patch", member, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.Patch }},
	{"delete", member, func(p pmprovidersv1alpha1.DefaultPermissions) string { return p.Delete }},
}

// Direct owner and member expressions can be represented in native RBAC.
func rolesFor(expression string) ([]string, bool) {
	switch strings.TrimSpace(expression) {
	case owner:
		return []string{owner}, true
	case member:
		return []string{member, owner}, true
	default:
		return nil, false
	}
}

// buildCatalog derives the rules of the platform-mesh:owner and
// platform-mesh:member ClusterRoles from the same inputs as the OpenFGA
// model. These are the core module, workspace APIBindings, and
// ProviderPermissions for the bound exports.
//
// APIBindings and APIResourceSchemas are read through the core export's claims,
// ProviderPermissions through the providers export.
func buildCatalog(ctx context.Context, workspaces Workspaces, cluster string) (roleCatalog, error) {
	catalog := roleCatalog{Rules: coreRules(), NamespaceRules: namespaceCoreRules()}
	workspace, err := workspaces.Core(cluster)
	if err != nil {
		return roleCatalog{}, err
	}
	var bindings kcpapisv1alpha2.APIBindingList
	if err := workspace.List(ctx, &bindings); err != nil {
		return roleCatalog{}, fmt.Errorf("listing APIBindings: %w", err)
	}
	sort.Slice(bindings.Items, func(i, j int) bool { return bindings.Items[i].Name < bindings.Items[j].Name })
	for i := range bindings.Items {
		b := &bindings.Items[i]
		export := b.Spec.Reference.Export
		if export == nil || pmauthorization.IsInternalAPIExport(export.Name) || len(b.Status.BoundResources) == 0 {
			continue
		}
		provider, err := workspaces.Core(b.Status.APIExportClusterName)
		if err != nil {
			return roleCatalog{}, err
		}
		var permissions *pmprovidersv1alpha1.ProviderPermissions
		if b.Status.APIExportClusterName != logicalcluster.From(b).String() {
			permissions, err = providerPermissions(ctx, provider, workspaces.Providers, b.Status.APIExportClusterName, export.Name)
			if err != nil {
				return roleCatalog{}, err
			}
		}
		for _, bound := range b.Status.BoundResources {
			var schema kcpapisv1alpha1.APIResourceSchema
			if err := provider.Get(ctx, ctrlruntimeclient.ObjectKey{Name: bound.Schema.Name}, &schema); err != nil {
				return roleCatalog{}, fmt.Errorf("getting APIResourceSchema %s of %s: %w", bound.Schema.Name, export.Name, err)
			}
			key := schema.Spec.Names.Singular + "." + schema.Spec.Group
			var policy pmprovidersv1alpha1.ResourcePermissions
			if permissions != nil {
				policy = permissions.Spec.Permissions[key]
			}
			expressions := map[string]string{}
			for _, v := range verbDefaults {
				expression := v.override(policy.DefaultPermissions)
				if expression == "" {
					expression = v.def
				}
				expressions[v.verb] = expression
			}
			for _, verb := range slices.Sorted(maps.Keys(policy.AdditionalPermissions)) {
				expression := policy.AdditionalPermissions[verb]
				if _, reserved := expressions[verb]; !reserved && verb != "*" && verb != "" {
					expressions[verb] = expression
				} else {
					delete(expressions, verb)
					catalog.NotExpressible = append(catalog.NotExpressible, fmt.Sprintf("invalid custom verb %q on %s", verb, key))
				}
			}
			verbs := map[string][]string{}
			for _, verb := range slices.Sorted(maps.Keys(expressions)) {
				expression := expressions[verb]
				roles, ok := rolesFor(expression)
				if !ok {
					catalog.NotExpressible = append(catalog.NotExpressible, fmt.Sprintf("%s %s: %q", verb, key, expression))
					continue
				}
				for _, role := range roles {
					verbs[role] = append(verbs[role], verb)
				}
			}
			for role, granted := range verbs {
				rule := rbacv1.PolicyRule{APIGroups: []string{bound.Group}, Resources: []string{bound.Resource}, Verbs: granted}
				catalog.Rules[role] = append(catalog.Rules[role], rule)
				if schema.Spec.Scope == apiextensionsv1.NamespaceScoped {
					catalog.NamespaceRules[role] = append(catalog.NamespaceRules[role], rule)
				}
			}
		}
	}
	return catalog, nil
}

// providerPermissions returns nil only when the providers API is unbound or the
// listing confirms that the export has no override.
func providerPermissions(ctx context.Context, core ctrlruntimeclient.Client, providers ClientFor, cluster, export string) (*pmprovidersv1alpha1.ProviderPermissions, error) {
	provider, err := providers(cluster)
	if errors.Is(err, multicluster.ErrClusterNotFound) {
		return nil, checkProvidersBinding(ctx, core, err)
	}
	if err != nil {
		return nil, err
	}
	var list pmprovidersv1alpha1.ProviderPermissionsList
	if err := provider.List(ctx, &list); err != nil {
		if meta.IsNoMatchError(err) {
			return nil, checkProvidersBinding(ctx, core, err)
		}
		return nil, fmt.Errorf("listing ProviderPermissions of %s: %w", export, err)
	}
	for i := range list.Items {
		if list.Items[i].Spec.APIExport.Ref.Name == export {
			return &list.Items[i], nil
		}
	}
	return nil, nil
}

func checkProvidersBinding(ctx context.Context, core ctrlruntimeclient.Client, discoveryErr error) error {
	var bindings kcpapisv1alpha2.APIBindingList
	if err := core.List(ctx, &bindings); err != nil {
		return fmt.Errorf("checking the providers APIBinding: %w", err)
	}
	for i := range bindings.Items {
		binding := &bindings.Items[i]
		if ref := binding.Spec.Reference.Export; ref != nil && ref.Name == pmprovidersv1alpha1.GroupName {
			return fmt.Errorf("waiting for ProviderPermissions in a workspace with a providers APIBinding: %w", discoveryErr)
		}
	}
	return nil
}
