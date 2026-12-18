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

package fixtures

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/bindings"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	kcpmanifests "go.platform-mesh.io/apis/static-assets/kcp"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	"go.platform-mesh.io/platform-mesh/tests/framework/manager"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
	"github.com/kcp-dev/logicalcluster/v3"
	clusterclient "github.com/kcp-dev/multicluster-provider/client"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"github.com/kcp-dev/sdk/apis/core"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
	kcptesting "github.com/kcp-dev/sdk/testing"
)

const (
	// SystemWorkspace is the workspace under :root holding the platform-mesh
	// APIExports, as in a real installation.
	SystemWorkspace = "platform-mesh-system"
	// OrgsWorkspace is the workspace under :root holding the orgs.
	OrgsWorkspace = "orgs"

	// SystemExport is the APIExport of the platform itself in
	// :root:platform-mesh-system. It serves the APIBindingRules.
	SystemExport = "system.platform-mesh.io"

	// BindingsResync is how often the bindings controller of the fixtures
	// looks at a workspace in which nothing changes, which is how a rule
	// created later reaches it. Shorter than deployed, so that tests do not
	// wait for it.
	BindingsResync = 5 * time.Second

	workspaceTypeTimeout = 30 * time.Second

	// orgsBindingGlob matches the APIBindings the manifests apply to
	// :root:orgs: the one that enrols it with the bindings controller, and
	// the exports of the components.
	orgsBindingGlob = "03-orgs/apibinding-*.yaml"
	// bindingRuleGlob matches the APIBindingRules of the manifests.
	bindingRuleGlob = "05-platform-mesh-system/apibindingrule-*.yaml"

	// fixtureRulePrefix starts the name of the APIBindingRules of
	// WithBindingRule.
	fixtureRulePrefix = "fixture-"
)

// workspaceTypeFiles are the WorkspaceTypes of :root, in creation order. The
// bindings type comes first: org, account and provider extend it.
var workspaceTypeFiles = []string{
	"02-root/00-workspace-type-bindings.yaml",
	"02-root/workspace-type-org.yaml",
	"02-root/01-workspace-type-orgs.yaml",
	"02-root/workspace-type-account.yaml",
	"workspace-type-providers.yaml",
	"02-root/workspace-type-provider.yaml",
}

// bindingsGlobs match what manages the APIBindings of workspaces, in the
// manifests no component owns: the bindings.core.platform-mesh.io APIExport,
// which serves no resources, with its endpoint slice, and the
// system.platform-mesh.io APIExport, which serves the APIBindingRules, with
// its schemas.
var bindingsGlobs = []string{
	"01-platform-mesh-system/apiresourceschema-*.core.platform-mesh.io.yaml",
	"01-platform-mesh-system/apiexport-" + pmcorev1alpha1.BindingsExportName + ".yaml",
	"01-platform-mesh-system/apiexport-" + SystemExport + ".yaml",
	"01-platform-mesh-system/apiexportendpointslice-" + pmcorev1alpha1.BindingsExportName + ".yaml",
}

// kcpTree is the kcp manifest tree of an installation with none of the
// optional components (Keycloak, OpenFGA, the terminal): its WorkspaceTypes
// and :root:orgs wait for no operator.
var kcpTree = func() fs.FS {
	tree, err := kcpmanifests.Tree(func(component string) bool {
		switch component {
		case pmkeycloakoperator.Name, pmopenfgaoperator.Name, terminalcontrollermanager.Name:
			return false
		}
		return true
	})
	if err != nil {
		panic(err)
	}
	return tree
}()

// manifestData renders the manifest templates without identity hashes.
var manifestData = map[string]any{
	"apiExportRootTenancyKcpIoIdentityHash": "",
}

// Platform is a platform-mesh-system tree in a kcp.
type Platform struct {
	// Orgs and OrgsClient are set only with WithOrgs.
	Root, System, Orgs                   logicalcluster.Path
	Cluster                              clusterclient.ClusterClient
	RootClient, SystemClient, OrgsClient ctrlruntimeclient.Client
}

// Option configures Install.
type Option func(*options)

type options struct {
	resources      []resourceGlob
	exports        []exportSplit
	bindings       []string
	workspaceTypes bool
	rules          []*unstructured.Unstructured
	noController   bool
	orgs           bool
	scheme         *runtime.Scheme
}

type resourceGlob struct {
	fsys fs.FS
	glob string
}

type exportSplit struct {
	name, from string
	resources  []string
}

// WithResources applies the files in fsys matching glob into
// :root:platform-mesh-system. Existing objects are kept.
func WithResources(fsys fs.FS, glob string) Option {
	return func(o *options) { o.resources = append(o.resources, resourceGlob{fsys: fsys, glob: glob}) }
}

// WithExport moves the named resources of the APIExport from into a new
// APIExport name sharing from's identity, the way the deployed manifests
// split fga.platform-mesh.io out of core.platform-mesh.io.
func WithExport(name, from string, resources ...string) Option {
	return func(o *options) {
		o.exports = append(o.exports, exportSplit{name: name, from: from, resources: resources})
	}
}

// WithBindings binds the named APIExports in :root:platform-mesh-system
// (see BindingFor) and waits for them to be Bound.
func WithBindings(exports ...string) Option {
	return func(o *options) { o.bindings = append(o.bindings, exports...) }
}

// WithWorkspaceTypes creates the WorkspaceTypes of the platform in :root
// (bindings, org, orgs, account, provider, providers) and what manages the
// APIBindings of their workspaces: the bindings.core.platform-mesh.io and
// system.platform-mesh.io APIExports, the APIBindingRules of the manifests
// for the exports that are installed, and the bindings controller, which
// Install runs in the test process. Without the controller a workspace of
// type org, account or provider never leaves phase Initializing.
func WithWorkspaceTypes() Option {
	return func(o *options) { o.workspaceTypes = true }
}

// WithBindingRule adds an APIBindingRule that makes every workspace of the
// WorkspaceType root:typeName, and of the types extending it, bind the named
// exports of :root:platform-mesh-system. The bindings are required: a new
// workspace stays in Initializing until they are bound. It implies
// WithWorkspaceTypes.
func WithBindingRule(typeName string, exports ...string) Option {
	return func(o *options) {
		o.workspaceTypes = true
		for _, export := range exports {
			o.rules = append(o.rules, bindingRule(typeName, export))
		}
	}
}

// WithoutBindingsController keeps Install from running the bindings
// controller, for a test that runs bindings.Run itself. Until it does, no
// workspace of type org, account or provider becomes Ready.
func WithoutBindingsController() Option {
	return func(o *options) { o.noController = true }
}

// WithOrgs creates :root:orgs and binds the exports the manifests bind
// there, bindings.core.platform-mesh.io among them, which enrols it with the
// bindings controller. It implies WithWorkspaceTypes.
func WithOrgs() Option {
	return func(o *options) { o.workspaceTypes, o.orgs = true, true }
}

// WithScheme sets the scheme of the returned clients (default scheme.New).
func WithScheme(s *runtime.Scheme) Option {
	return func(o *options) { o.scheme = s }
}

// Install creates :root:platform-mesh-system (reusing an existing one) and
// applies the options: schemas, exports, bindings, other resources,
// WorkspaceTypes, APIBindingRules, :root:orgs. It waits until every bound
// export's APIExportEndpointSlice has a URL. With WorkspaceTypes it runs the
// bindings controller (see startBindingsController), and with :root:orgs it
// waits until the controller has settled the APIBindings of that workspace.
func Install(t testing.TB, instance *kcptc.Instance, opts ...Option) *Platform {
	t.Helper()
	o := &options{}
	for _, opt := range opts {
		opt(o)
	}
	if o.scheme == nil {
		o.scheme = scheme.New(t)
	}

	cluster, err := clusterclient.New(instance.BaseConfig(), ctrlruntimeclient.Options{Scheme: o.scheme})
	require.NoError(t, err, "building kcp cluster client")
	root := core.RootCluster.Path()
	p := &Platform{Root: root, System: root.Join(SystemWorkspace), Cluster: cluster}
	p.RootClient = p.Cluster.Cluster(root)
	_, err = instance.CreateWorkspace(t.Context(), p.System.String(), kcptc.WaitForReachable())
	require.NoError(t, err, "creating workspace %s", p.System)
	p.SystemClient = p.Cluster.Cluster(p.System)

	ids := rootIdentities(t, p.RootClient)
	var resources []*unstructured.Unstructured
	for _, r := range o.resources {
		resources = append(resources, readFS(t, r.fsys, r.glob)...)
	}
	// Whether or not this call installs them: every suite on a kcp has to
	// install the same exports.
	resources = dropPlatformResources(t, resources)
	if o.workspaceTypes {
		for _, glob := range bindingsGlobs {
			resources = append(resources, readRendered(t, kcpmanifests.Platform, glob)...)
		}
	}
	for _, obj := range resources {
		ids.patch(obj)
	}
	for _, split := range o.exports {
		resources = splitExport(t, resources, split)
	}
	resources = sortForApply(resources)
	// Schemas and exports first, the rest after the bindings it may need.
	split := 0
	for split < len(resources) && resources[split].GroupVersionKind().Group == apisGroup &&
		(resources[split].GetKind() == "APIResourceSchema" || resources[split].GetKind() == "APIExport") {
		split++
	}
	Apply(t, p.SystemClient, toObjects(resources[:split])...)

	served := map[string]bool{} // exports in platform-mesh-system something binds to
	bind := func(cl ctrlruntimeclient.Client, name string) {
		// The export in kcp, not the manifest: existing ones are kept as is.
		export := &kcpapisv1alpha2.APIExport{}
		require.NoError(t, p.SystemClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, export), "getting APIExport %s", name)
		Apply(t, cl, BindingFor(export, p.System))
		wait.APIBindingBound(t, cl, name)
		served[name] = true
	}
	for _, name := range o.bindings {
		bind(p.SystemClient, name)
	}
	if o.workspaceTypes {
		// The APIBindingRules are objects of platform-mesh-system.
		bind(p.SystemClient, SystemExport)
	}
	Apply(t, p.SystemClient, toObjects(resources[split:])...)

	if o.workspaceTypes {
		installWorkspaceTypes(t, p)
		installBindingRules(t, p, o.rules)
		if !o.noController {
			startBindingsController(t, instance)
		}
	}
	if o.orgs {
		p.Orgs = root.Join(OrgsWorkspace)
		_, err = instance.CreateWorkspace(t.Context(), p.Orgs.String(), kcptc.With(kcptesting.WithType(root, "orgs")), kcptc.WaitForReachable())
		require.NoError(t, err, "creating workspace %s", p.Orgs)
		p.OrgsClient = p.Cluster.Cluster(p.Orgs)
		for _, name := range orgsBindings(t) {
			if !exportExists(t, p.SystemClient, name) {
				t.Logf("%s: not binding %s:%s, not installed", p.Orgs, p.System, name)
				continue
			}
			bind(p.OrgsClient, name)
		}
	}

	for name := range served {
		wait.EndpointSliceServed(t, p.SystemClient, name)
	}
	if o.orgs && !o.noController {
		// kcp gave :root:orgs the default bindings of the universal type;
		// the tests start once the controller has taken them over, as the
		// rule kcp-tenancy of the manifests asks.
		wait.BindingsSynced(t, p.OrgsClient, universalExports...)
	}
	return p
}

// BindingFor returns an APIBinding to export, accepting every permission
// claim it makes (defaultSelector or matchAll).
func BindingFor(export *kcpapisv1alpha2.APIExport, path logicalcluster.Path) *kcpapisv1alpha2.APIBinding {
	claims := make([]kcpapisv1alpha2.AcceptablePermissionClaim, 0, len(export.Spec.PermissionClaims))
	for _, claim := range export.Spec.PermissionClaims {
		selector := kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true}
		if claim.DefaultSelector != nil {
			selector = *claim.DefaultSelector
		}
		claims = append(claims, kcpapisv1alpha2.AcceptablePermissionClaim{
			ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{
				PermissionClaim: kcpapisv1alpha2.PermissionClaim{
					GroupResource: claim.GroupResource,
					Verbs:         claim.Verbs,
					IdentityHash:  claim.IdentityHash,
				},
				Selector: selector,
			},
			State: kcpapisv1alpha2.ClaimAccepted,
		})
	}
	return &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: export.Name},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{Path: path.String(), Name: export.Name},
			},
			PermissionClaims: claims,
		},
	}
}

// universalExports are the APIExports of :root that kcp binds in a workspace
// of a type extending universal, under generated names, and that the rule
// kcp-tenancy of the manifests asks for.
var universalExports = []string{"tenancy.kcp.io", "topology.kcp.io"}

// platformExports are the APIExports of bindingsGlobs.
var platformExports = []string{pmcorev1alpha1.BindingsExportName, SystemExport}

// dropPlatformResources takes the resources that the platform's own
// APIExports serve out of every other APIExport in objs, as cmd/pm does with
// the exports of the components. The generated export of the
// account-operator serves APIExportPolicies and
// IdentityProviderConfigurations, which system.platform-mesh.io serves too,
// and two exports serving one resource cannot both be bound in a workspace:
// platform-mesh-system binds both.
func dropPlatformResources(t testing.TB, objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	t.Helper()
	served := map[string]bool{}
	for _, name := range platformExports {
		for _, export := range readRendered(t, kcpmanifests.Platform, "01-platform-mesh-system/apiexport-"+name+".yaml") {
			for _, key := range exportResources(export) {
				served[key] = true
			}
		}
	}
	for _, obj := range objs {
		if obj.GroupVersionKind().Group != apisGroup || obj.GetKind() != "APIExport" {
			continue
		}
		if slices.Contains(platformExports, obj.GetName()) {
			continue
		}
		all, _, _ := unstructured.NestedSlice(obj.Object, "spec", "resources")
		kept := make([]any, 0, len(all))
		for _, r := range all {
			if m, ok := r.(map[string]any); ok && served[fmt.Sprint(m["name"])+"."+fmt.Sprint(m["group"])] {
				continue
			}
			kept = append(kept, r)
		}
		if len(kept) != len(all) {
			require.NoError(t, unstructured.SetNestedSlice(obj.Object, kept, "spec", "resources"))
		}
	}
	return objs
}

// exportResources returns what an APIExport serves, each as "<resource>.<group>".
func exportResources(export *unstructured.Unstructured) []string {
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	out := make([]string, 0, len(resources))
	for _, r := range resources {
		if m, ok := r.(map[string]any); ok {
			out = append(out, fmt.Sprint(m["name"])+"."+fmt.Sprint(m["group"]))
		}
	}
	return out
}

// splitExport moves s.resources from APIExport s.from into a new APIExport
// s.name sharing s.from's identity secret (kcp-system/<from>).
func splitExport(t testing.TB, objs []*unstructured.Unstructured, s exportSplit) []*unstructured.Unstructured {
	t.Helper()
	var from *unstructured.Unstructured
	for _, obj := range objs {
		if obj.GroupVersionKind().Group == apisGroup && obj.GetKind() == "APIExport" && obj.GetName() == s.from {
			from = obj
			break
		}
	}
	require.NotNil(t, from, "WithExport(%s): APIExport %s is not among the resources", s.name, s.from)

	all, _, err := unstructured.NestedSlice(from.Object, "spec", "resources")
	require.NoError(t, err, "WithExport(%s): reading spec.resources of APIExport %s", s.name, s.from)
	want := map[string]bool{}
	for _, name := range s.resources {
		want[name] = true
	}
	var kept, moved []any
	for _, r := range all {
		if m, ok := r.(map[string]any); ok && want[fmt.Sprint(m["name"])] {
			delete(want, fmt.Sprint(m["name"]))
			moved = append(moved, r)
			continue
		}
		kept = append(kept, r)
	}
	require.Empty(t, want, "WithExport(%s): APIExport %s does not serve these resources", s.name, s.from)
	require.NoError(t, unstructured.SetNestedSlice(from.Object, kept, "spec", "resources"))

	export := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apisGroup + "/v1alpha2",
		"kind":       "APIExport",
		"metadata":   map[string]any{"name": s.name},
		"spec": map[string]any{
			"identity":  map[string]any{"secretRef": map[string]any{"namespace": "kcp-system", "name": s.from}},
			"resources": moved,
		},
	}}
	return append(objs, export)
}

// Render executes raw as a text/template with data; missing keys are errors.
func Render(t testing.TB, raw []byte, data map[string]any) []byte {
	t.Helper()
	out, err := pmbootstrap.Render(raw, data, pmbootstrap.MissingKeyError())
	require.NoError(t, err)
	return out
}

// readRendered decodes every file of the manifest tree fsys matching glob,
// rendered without identity hashes, in lexical file order.
func readRendered(t testing.TB, fsys fs.FS, glob string) []*unstructured.Unstructured {
	t.Helper()
	files, err := fs.Glob(fsys, glob)
	require.NoError(t, err, "matching %q", glob)
	require.NotEmpty(t, files, "no files match %q", glob)
	objs := make([]*unstructured.Unstructured, 0, len(files))
	for _, file := range files {
		raw, err := fs.ReadFile(fsys, file)
		require.NoError(t, err, "reading %s", file)
		objs = append(objs, Decode(t, Render(t, raw, manifestData))...)
	}
	return objs
}

// installWorkspaceTypes creates workspaceTypeFiles in :root, dropping
// extends that refer to types not installed (their workspaces would never
// initialise).
func installWorkspaceTypes(t testing.TB, p *Platform) {
	t.Helper()
	for _, file := range workspaceTypeFiles {
		for _, wst := range readRendered(t, kcpTree, file) {
			extends, _, _ := unstructured.NestedSlice(wst.Object, "spec", "extend", "with")
			keptExtends := make([]any, 0, len(extends))
			for _, e := range extends {
				ref, _ := e.(map[string]any)
				if ref["path"] == core.RootCluster.String() && !workspaceTypeExists(t, p.RootClient, fmt.Sprint(ref["name"])) {
					t.Logf("WorkspaceType %s: dropping extend of %s:%s, not installed", wst.GetName(), ref["path"], ref["name"])
					continue
				}
				keptExtends = append(keptExtends, e)
			}
			if len(keptExtends) == 0 {
				unstructured.RemoveNestedField(wst.Object, "spec", "extend")
			} else {
				require.NoError(t, unstructured.SetNestedSlice(wst.Object, keptExtends, "spec", "extend", "with"))
			}

			// Admission can lag behind a WorkspaceType created a moment ago.
			wait.Eventually(t, func() (bool, string) {
				err := p.RootClient.Create(t.Context(), wst.DeepCopy())
				if err == nil || apierrors.IsAlreadyExists(err) {
					return true, ""
				}
				return false, err.Error()
			}, workspaceTypeTimeout, 500*time.Millisecond, "WorkspaceType %s should be created", wst.GetName())
		}
	}
}

// installBindingRules creates the APIBindingRules of the manifests and extra
// in :root:platform-mesh-system, each cut down to the APIExports that exist:
// a required rule for an export that is not installed would keep every new
// workspace it selects in Initializing.
func installBindingRules(t testing.TB, p *Platform, extra []*unstructured.Unstructured) {
	t.Helper()
	exists := func(ref pmcorev1alpha1.ExportReference) bool {
		return exportExists(t, p.Cluster.Cluster(logicalcluster.NewPath(ref.Path)), ref.Name)
	}
	for _, rule := range append(readRendered(t, kcpTree, bindingRuleGlob), extra...) {
		kept, dropped := installedBindings(t, rule, exists)
		for _, ref := range dropped {
			t.Logf("APIBindingRule %s: dropping the binding of %s:%s, not installed", rule.GetName(), ref.Path, ref.Name)
		}
		if kept == nil {
			continue
		}
		// kcp serves the API a moment after its binding is bound.
		wait.Eventually(t, func() (bool, string) {
			err := p.SystemClient.Create(t.Context(), kept.DeepCopy())
			if err == nil || apierrors.IsAlreadyExists(err) {
				return true, ""
			}
			return false, err.Error()
		}, wait.Timeout, wait.Tick, "APIBindingRule %s should be created", rule.GetName())
	}
}

// installedBindings returns the rule with the bindings whose APIExport
// exists, nil when none does, and the exports it left out.
func installedBindings(t testing.TB, rule *unstructured.Unstructured, exists func(pmcorev1alpha1.ExportReference) bool) (*unstructured.Unstructured, []pmcorev1alpha1.ExportReference) {
	t.Helper()
	all, _, err := unstructured.NestedSlice(rule.Object, "spec", "bindings")
	require.NoError(t, err, "APIBindingRule %s: reading spec.bindings", rule.GetName())
	var kept []any
	var dropped []pmcorev1alpha1.ExportReference
	for _, b := range all {
		binding, ok := b.(map[string]any)
		require.True(t, ok, "APIBindingRule %s: spec.bindings holds a %T", rule.GetName(), b)
		ref := pmcorev1alpha1.ExportReference{}
		ref.Name, _, _ = unstructured.NestedString(binding, "export", "name")
		ref.Path, _, _ = unstructured.NestedString(binding, "export", "path")
		if !exists(ref) {
			dropped = append(dropped, ref)
			continue
		}
		kept = append(kept, b)
	}
	if len(kept) == 0 {
		return nil, dropped
	}
	out := rule.DeepCopy()
	require.NoError(t, unstructured.SetNestedSlice(out.Object, kept, "spec", "bindings"))
	return out, dropped
}

// bindingRule returns the APIBindingRule of WithBindingRule.
func bindingRule(typeName, export string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": pmcorev1alpha1.SchemeGroupVersion.String(),
		"kind":       "APIBindingRule",
		"metadata":   map[string]any{"name": fixtureRulePrefix + typeName + "-" + export},
		"spec": map[string]any{
			"selector": []any{map[string]any{
				"workspaceTypes": []any{map[string]any{"name": typeName, "path": core.RootCluster.String()}},
			}},
			"bindings": []any{map[string]any{
				"export": map[string]any{"name": export, "path": core.RootCluster.Path().Join(SystemWorkspace).String()},
			}},
			"required": true,
		},
	}}
}

var (
	bindingsMu sync.Mutex
	// bindingsHost is the kcp the bindings controller of this process runs
	// on, bindingsErr what it returned if it stopped.
	bindingsHost string
	bindingsErr  error
)

// startBindingsController runs the bindings controller of the
// account-operator (the initializer of the WorkspaceType root:bindings and
// the controller of the enrolled workspaces) against instance, with the
// options app.Run of the account-operator defaults to but a shorter resync.
//
// It runs once per test process and until the process ends, not until t
// does: controller-runtime refuses a second controller of the same name in a
// process, and bindings.Run names its controllers, so it cannot be stopped
// and started again for the next test. For the same reason a process gets it
// on one kcp only. Several test processes on one kcp each run one; they do
// the same thing.
func startBindingsController(t testing.TB, instance *kcptc.Instance) {
	t.Helper()
	cfg := instance.BaseConfig()
	bindingsMu.Lock()
	defer bindingsMu.Unlock()
	require.NoError(t, bindingsErr, "the bindings controller stopped")
	if bindingsHost == cfg.Host {
		return
	}
	require.Empty(t, bindingsHost, "the bindings controller of this process runs on another kcp already; use WithoutBindingsController and run bindings.Run yourself")
	bindingsHost = cfg.Host

	manager.SetLogger()
	go func() {
		err := bindings.Run(context.Background(), cfg, bindings.Options{
			SystemWorkspace: core.RootCluster.Path().Join(SystemWorkspace).String(),
			TypeWorkspace:   core.RootCluster.String(),
			NormalizeNames:  true,
			Resync:          BindingsResync,
		})
		if err != nil {
			// Nobody initializes workspaces any more: say why the tests
			// are about to time out.
			fmt.Fprintf(os.Stderr, "fixtures: the bindings controller stopped: %v\n", err)
			bindingsMu.Lock()
			bindingsErr = err
			bindingsMu.Unlock()
		}
	}()
}

// orgsBindings returns the platform-mesh-system exports the manifests bind in :root:orgs.
func orgsBindings(t testing.TB) []string {
	t.Helper()
	var exports []string //nolint:prealloc // one per rendered manifest, read in the loop
	for _, binding := range readRendered(t, kcpTree, orgsBindingGlob) {
		export, _, err := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
		require.NoError(t, err, "APIBinding %s: reading the bound export", binding.GetName())
		require.NotEmpty(t, export, "APIBinding %s: no bound export", binding.GetName())
		exports = append(exports, export)
	}
	return exports
}

func workspaceTypeExists(t testing.TB, root ctrlruntimeclient.Client, name string) bool {
	t.Helper()
	err := root.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, &kcptenancyv1alpha1.WorkspaceType{})
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err, "getting WorkspaceType %s", name)
	return true
}

func exportExists(t testing.TB, cl ctrlruntimeclient.Client, name string) bool {
	t.Helper()
	export := &unstructured.Unstructured{}
	export.SetAPIVersion(apisGroup + "/v1alpha2")
	export.SetKind("APIExport")
	err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, export)
	if apierrors.IsNotFound(err) {
		return false
	}
	require.NoError(t, err, "getting APIExport %s", name)
	return true
}
