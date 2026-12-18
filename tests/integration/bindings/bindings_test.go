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

package bindings

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/bindings"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/platform-mesh/tests/framework/fixtures"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"
	"go.platform-mesh.io/platform-mesh/tests/framework/manager"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/rand"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
	"github.com/kcp-dev/logicalcluster/v3"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
	kcptesting "github.com/kcp-dev/sdk/testing"
)

const (
	// resync is the resync period of the controller under test: how often
	// it looks at a workspace in which nothing changes.
	resync = 2 * time.Second
	// settle is how long a rule or an APIExport that changed takes to reach
	// a workspace at most: the controller remembers rules for 5s and
	// APIExports, also that one is missing, for 15s, then the next resync.
	settle = 90 * time.Second
	tick   = 250 * time.Millisecond
)

// env is what the tests share: the platform, the controller, a WorkspaceType
// extending root:bindings and a workspace to create workspaces of it in.
type env struct {
	instance *kcptc.Instance
	platform *fixtures.Platform
	// typeName is a WorkspaceType in :root that extends root:bindings and
	// nothing else, so kcp gives its workspaces no APIBinding.
	typeName string
	// parent holds the workspaces of the tests and their APIExports.
	parent       logicalcluster.Path
	parentClient ctrlruntimeclient.Client
}

var (
	startController sync.Once
	// suffix keeps the names of this run apart from an earlier run on a kcp
	// that was kept.
	suffix = rand.String(5)
)

// setup installs the platform without the controller of the fixtures and
// runs bindings.Run with a short resync, once for the test process:
// controller-runtime refuses a second controller of the same name.
func setup(t *testing.T) *env {
	t.Helper()
	instance, err := kcp.Bindings(t.Context())
	require.NoError(t, err)
	p := fixtures.Install(t, instance,
		fixtures.WithScheme(scheme.New(t, pmcorev1alpha1.AddToScheme)),
		fixtures.WithWorkspaceTypes(),
		fixtures.WithoutBindingsController(),
	)
	startController.Do(func() {
		manager.SetLogger()
		go func() {
			err := bindings.Run(context.Background(), instance.BaseConfig(), bindings.Options{NormalizeNames: true, Resync: resync})
			if err != nil {
				fmt.Fprintf(os.Stderr, "the bindings controller stopped: %v\n", err)
			}
		}()
	})

	e := &env{instance: instance, platform: p, typeName: "bt-" + suffix}
	fixtures.Apply(t, p.RootClient, &kcptenancyv1alpha1.WorkspaceType{
		ObjectMeta: metav1.ObjectMeta{Name: e.typeName},
		Spec: kcptenancyv1alpha1.WorkspaceTypeSpec{
			Extend: kcptenancyv1alpha1.WorkspaceTypeExtension{With: []kcptenancyv1alpha1.WorkspaceTypeReference{
				{Name: pmcorev1alpha1.BindingsWorkspaceTypeName, Path: "root"},
			}},
		},
	})
	// Of type universal: the default type of the children of root allows
	// no children of the type of the tests.
	e.parent, err = instance.CreateWorkspace(t.Context(), "root:bindings-"+suffix, universal, kcptc.WaitForReachable())
	require.NoError(t, err)
	e.parentClient = p.Cluster.Cluster(e.parent)
	return e
}

var universal = kcptc.With(kcptesting.WithType(logicalcluster.NewPath("root"), "universal"))

// workspace is a workspace of the tests.
type workspace struct {
	path    logicalcluster.Path
	cluster string
	client  ctrlruntimeclient.Client
}

// start creates the Workspace name of the type of the tests in parent and
// does not wait for it.
func (e *env) start(t *testing.T, parent logicalcluster.Path, name string) {
	t.Helper()
	ws := &kcptenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: kcptenancyv1alpha1.WorkspaceSpec{
			Type: &kcptenancyv1alpha1.WorkspaceTypeReference{Name: kcptenancyv1alpha1.WorkspaceTypeName(e.typeName), Path: "root"},
		},
	}
	// Admission can lag behind a WorkspaceType created a moment ago.
	wait.Eventually(t, func() (bool, string) {
		if err := e.platform.Cluster.Cluster(parent).Create(t.Context(), ws.DeepCopy()); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, wait.Timeout, tick, "creating workspace %s:%s", parent, name)
}

func (e *env) phase(t *testing.T, parent logicalcluster.Path, name string) kcpcorev1alpha1.LogicalClusterPhaseType {
	t.Helper()
	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, e.platform.Cluster.Cluster(parent).Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, ws))
	return ws.Status.Phase
}

// ready waits for the Workspace to be Ready and returns it. It does not wait
// for the front-proxy: the caller's first read may have to.
func (e *env) ready(t *testing.T, parent logicalcluster.Path, name string) workspace {
	t.Helper()
	parentClient := e.platform.Cluster.Cluster(parent)
	wait.WorkspaceReadyWithin(t, parentClient, name, settle, 50*time.Millisecond)
	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, parentClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, ws))
	path := parent.Join(name)
	return workspace{path: path, cluster: ws.Spec.Cluster, client: e.platform.Cluster.Cluster(path)}
}

// create creates a workspace of the type of the tests in the parent of the
// tests and waits until its APIBindings are settled.
func (e *env) create(t *testing.T, prefix string) workspace {
	t.Helper()
	name := prefix + "-" + rand.String(5)
	e.start(t, e.parent, name)
	ws := e.ready(t, e.parent, name)
	wait.BindingsSynced(t, ws.client)
	return ws
}

// export creates an APIExport named <plural>.<suffix>.bindings.test in the
// workspace of cl, serving the cluster-scoped resource <plural> of the group
// of that name, and returns its reference.
func (e *env) export(t *testing.T, at logicalcluster.Path, plural string) pmcorev1alpha1.ExportReference {
	t.Helper()
	group := plural + "." + suffix + ".bindings.test"
	kind := strings.ToUpper(plural[:1]) + plural[1:len(plural)-1]
	objs := fixtures.Decode(t, fmt.Appendf(nil, `
apiVersion: apis.kcp.io/v1alpha1
kind: APIResourceSchema
metadata:
  name: v1.%[1]s.%[2]s
spec:
  group: %[2]s
  names: {kind: %[3]s, listKind: %[3]sList, plural: %[1]s, singular: %[4]s}
  scope: Cluster
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      type: object
      x-kubernetes-preserve-unknown-fields: true
---
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: %[2]s
spec:
  resources:
  - group: %[2]s
    name: %[1]s
    schema: v1.%[1]s.%[2]s
    storage: {crd: {}}
`, plural, group, kind, strings.ToLower(kind)))
	cl := e.platform.Cluster.Cluster(at)
	for _, obj := range objs {
		fixtures.Apply(t, cl, obj)
	}
	return pmcorev1alpha1.ExportReference{Name: group, Path: at.String()}
}

// rule creates an APIBindingRule in :root:platform-mesh-system and deletes
// it when the test ends.
func (e *env) rule(t *testing.T, name string, required bool, selector pmcorev1alpha1.WorkspaceSelectorTerm, exports ...pmcorev1alpha1.ExportReference) *pmcorev1alpha1.APIBindingRule {
	t.Helper()
	rule := &pmcorev1alpha1.APIBindingRule{
		ObjectMeta: metav1.ObjectMeta{Name: name + "-" + rand.String(5)},
		Spec: pmcorev1alpha1.APIBindingRuleSpec{
			Selector: []pmcorev1alpha1.WorkspaceSelectorTerm{selector},
			Required: required,
		},
	}
	for _, ref := range exports {
		rule.Spec.Bindings = append(rule.Spec.Bindings, pmcorev1alpha1.RuleBinding{Export: ref})
	}
	require.NoError(t, bindings.Validate(rule))
	require.NoError(t, e.platform.SystemClient.Create(t.Context(), rule))
	t.Cleanup(func() {
		_ = e.platform.SystemClient.Delete(context.Background(), rule)
	})
	return rule
}

func at(path logicalcluster.Path) pmcorev1alpha1.WorkspaceSelectorTerm {
	return pmcorev1alpha1.WorkspaceSelectorTerm{Paths: []string{path.String()}}
}

func getBinding(t *testing.T, cl ctrlruntimeclient.Client, name string) (*kcpapisv1alpha2.APIBinding, error) {
	t.Helper()
	binding := &kcpapisv1alpha2.APIBinding{}
	err := cl.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, binding)
	return binding, err
}

// waitManaged waits until the workspace binds the export with a managed
// APIBinding named after it, Bound, with nothing in flight, and returns the
// binding.
func waitManaged(t *testing.T, ws workspace, ref pmcorev1alpha1.ExportReference) *kcpapisv1alpha2.APIBinding {
	t.Helper()
	var binding *kcpapisv1alpha2.APIBinding
	wait.Eventually(t, func() (bool, string) {
		all, err := wait.CheckBindingsSynced(t.Context(), ws.client, ref.Name)
		if err != nil {
			return false, err.Error()
		}
		binding = all[ref.Name]
		return true, ""
	}, settle, tick, "%s should bind %s:%s", ws.path, ref.Path, ref.Name)
	require.Equal(t, ref.Path, binding.Spec.Reference.Export.Path)
	return binding
}

// requireRules: the APIBinding names exactly these rules as the ones that
// ask for it, and is not marked stale.
func requireRules(t *testing.T, binding *kcpapisv1alpha2.APIBinding, rules ...*pmcorev1alpha1.APIBindingRule) {
	t.Helper()
	names := make([]string, 0, len(rules))
	for _, rule := range rules {
		names = append(names, rule.Name)
	}
	slices.Sort(names)
	require.Equal(t, strings.Join(names, ","), binding.Annotations[pmcorev1alpha1.BindingRulesAnnotation], "annotation %s of APIBinding %s", pmcorev1alpha1.BindingRulesAnnotation, binding.Name)
	require.NotContains(t, binding.Annotations, pmcorev1alpha1.StaleBindingAnnotation, "APIBinding %s", binding.Name)
}

// a: a new workspace of a type extending root:bindings is held in
// Initializing until its required bindings are Bound.
func TestNewWorkspaceIsInitialized(t *testing.T) {
	e := setup(t)
	name := "new-" + rand.String(5)
	widgets := e.export(t, e.parent, "awidgets")
	// By type and path: the type of the tests is selected because it is
	// named, org workspaces because their type extends a named one.
	selector := at(e.parent.Join(name))
	selector.WorkspaceTypes = []pmcorev1alpha1.WorkspaceTypeReference{{Name: e.typeName, Path: "root"}}
	rule := e.rule(t, "a-required", true, selector, widgets)
	// The controller remembers the rules for a few seconds.
	time.Sleep(6 * time.Second)

	e.start(t, e.parent, name)
	ws := e.ready(t, e.parent, name)

	// The first look at a Ready workspace: nothing is left to happen.
	list := &kcpapisv1alpha2.APIBindingList{}
	wait.Eventually(t, func() (bool, string) {
		if err := ws.client.List(t.Context(), list); err != nil {
			return false, err.Error() // the front-proxy learns about the workspace
		}
		return true, ""
	}, wait.Timeout, 50*time.Millisecond, "listing the APIBindings of %s", ws.path)
	got := map[string]kcpapisv1alpha2.APIBinding{}
	for _, b := range list.Items {
		got[b.Name] = b
	}
	require.Len(t, got, 2, "the binding that enrols the workspace and the one the rule requires, each once: %v", got)
	for _, export := range []string{pmcorev1alpha1.BindingsExportName, widgets.Name} {
		b, ok := got[export]
		require.True(t, ok, "an APIBinding named exactly %s", export)
		require.Equal(t, export, b.Spec.Reference.Export.Name)
		require.Equal(t, kcpapisv1alpha2.APIBindingPhaseBound, b.Status.Phase, "%s is Bound when the workspace becomes Ready", export)
		require.Equal(t, "true", b.Labels[pmcorev1alpha1.ManagedBindingLabel], export)
	}
	lc := &kcpcorev1alpha1.LogicalCluster{}
	require.NoError(t, ws.client.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: kcpcorev1alpha1.LogicalClusterName}, lc))
	require.Empty(t, lc.Status.Initializers)

	// Each says who asked for it: the rule, and nobody for the binding that
	// enrols the workspace.
	all := wait.BindingsSynced(t, ws.client, widgets.Name)
	requireRules(t, all[widgets.Name], rule)
	requireRules(t, all[pmcorev1alpha1.BindingsExportName])
}

// b, c: a rule added after a workspace exists reaches it; removing the rule
// leaves the binding and marks it stale, until a rule asks for it again.
func TestRuleAddedAndRemoved(t *testing.T) {
	e := setup(t)
	ws := e.create(t, "rule")
	widgets := e.export(t, e.parent, "bwidgets")

	_, err := getBinding(t, ws.client, widgets.Name)
	require.True(t, apierrors.IsNotFound(err), "no rule yet: %v", err)
	rule := e.rule(t, "b-later", false, at(ws.path), widgets)
	t.Run("b: a rule added later reaches the workspace", func(t *testing.T) {
		requireRules(t, waitManaged(t, ws, widgets), rule)
	})
	if t.Failed() {
		return
	}
	before, err := getBinding(t, ws.client, widgets.Name)
	require.NoError(t, err)

	t.Run("c: removing the rule leaves the binding and marks it stale", func(t *testing.T) {
		require.NoError(t, e.platform.SystemClient.Delete(t.Context(), rule))

		wait.Eventually(t, func() (bool, string) {
			b, err := getBinding(t, ws.client, widgets.Name)
			if err != nil {
				return false, err.Error()
			}
			_, named := b.Annotations[pmcorev1alpha1.BindingRulesAnnotation]
			if b.Annotations[pmcorev1alpha1.StaleBindingAnnotation] != "true" || named {
				return false, fmt.Sprintf("annotations: %v", b.Annotations)
			}
			return true, ""
		}, settle, tick, "the binding of the removed rule should be marked stale and name no rule")

		// And it stays: deleting it would delete the objects of its API.
		time.Sleep(3 * resync)
		after, err := getBinding(t, ws.client, widgets.Name)
		require.NoError(t, err, "the APIBinding of a removed rule is left in place")
		require.Equal(t, before.UID, after.UID)
		require.Nil(t, after.DeletionTimestamp)
		require.Equal(t, kcpapisv1alpha2.APIBindingPhaseBound, after.Status.Phase)
		require.Equal(t, "true", after.Labels[pmcorev1alpha1.ManagedBindingLabel], "a stale binding is still a managed one")
		require.Equal(t, "true", after.Annotations[pmcorev1alpha1.StaleBindingAnnotation])
		// The workspace is settled with it.
		_, err = wait.CheckBindingsSynced(t.Context(), ws.client)
		require.NoError(t, err)
	})
	if t.Failed() {
		return
	}

	t.Run("c: a rule that asks for it again takes the mark off", func(t *testing.T) {
		again := e.rule(t, "c-again", false, at(ws.path), widgets)
		wait.Eventually(t, func() (bool, string) {
			b, err := getBinding(t, ws.client, widgets.Name)
			if err != nil {
				return false, err.Error()
			}
			_, stale := b.Annotations[pmcorev1alpha1.StaleBindingAnnotation]
			if stale || b.Annotations[pmcorev1alpha1.BindingRulesAnnotation] != again.Name {
				return false, fmt.Sprintf("annotations: %v", b.Annotations)
			}
			return true, ""
		}, settle, tick, "the binding should name the new rule and not be stale")
		after := waitManaged(t, ws, widgets)
		require.Equal(t, before.UID, after.UID, "the same APIBinding, not a new one")
	})
}

// d: a managed binding deleted by hand is created again.
func TestDeletedBindingIsRecreated(t *testing.T) {
	e := setup(t)
	ws := e.create(t, "recreate")
	widgets := e.export(t, e.parent, "dwidgets")
	e.rule(t, "d-recreate", true, at(ws.path), widgets)
	first := waitManaged(t, ws, widgets)

	require.NoError(t, ws.client.Delete(t.Context(), first))
	wait.Eventually(t, func() (bool, string) {
		again, err := getBinding(t, ws.client, widgets.Name)
		if err != nil {
			return false, err.Error()
		}
		if again.UID == first.UID {
			return false, "the deleted APIBinding is still there"
		}
		if again.Status.Phase != kcpapisv1alpha2.APIBindingPhaseBound {
			return false, "phase " + string(again.Status.Phase)
		}
		return true, ""
	}, settle, tick, "the APIBinding %s should be created again", widgets.Name)
	again := waitManaged(t, ws, widgets)
	require.NotEqual(t, first.UID, again.UID)
}

// e: a binding that is not named after its export, as kcp names the default
// bindings of a WorkspaceType, is replaced by one that is; the objects of
// its API stay.
func TestNameIsNormalized(t *testing.T) {
	e := setup(t)
	ws := e.create(t, "rename")
	widgets := e.export(t, e.parent, "ewidgets")
	oldName := widgets.Name + "-abcde"

	// kcp checks the permission to bind against what it has seen of the
	// export, which was created a moment ago: until it has, the binding is
	// refused.
	wait.Eventually(t, func() (bool, string) {
		err := ws.client.Create(t.Context(), &kcpapisv1alpha2.APIBinding{
			ObjectMeta: metav1.ObjectMeta{Name: oldName},
			Spec: kcpapisv1alpha2.APIBindingSpec{Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{Name: widgets.Name, Path: widgets.Path},
			}},
		})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return false, err.Error()
		}
		return true, ""
	}, settle, tick, "the APIBinding %s should be created", oldName)
	wait.APIBindingBound(t, ws.client, oldName)

	widget := &unstructured.Unstructured{}
	widget.SetAPIVersion(widgets.Name + "/v1")
	widget.SetKind("Ewidget")
	widget.SetName("kept")
	require.NoError(t, unstructured.SetNestedField(widget.Object, "value", "spec", "field"))
	// The REST mapping can lag behind Bound.
	wait.Eventually(t, func() (bool, string) {
		if err := ws.client.Create(t.Context(), widget); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, wait.Timeout, tick, "creating an object of the bound API")
	uid := widget.GetUID()
	require.NotEmpty(t, uid)

	rule := e.rule(t, "e-rename", true, at(ws.path), widgets)
	requireRules(t, waitManaged(t, ws, widgets), rule)

	wait.Eventually(t, func() (bool, string) {
		_, err := getBinding(t, ws.client, oldName)
		if err := wait.CheckGone(err, "APIBinding "+oldName); err != nil {
			return false, err.Error()
		}
		return true, ""
	}, settle, tick, "the APIBinding %s should be gone once %s has taken over", oldName, widgets.Name)

	list := &kcpapisv1alpha2.APIBindingList{}
	require.NoError(t, ws.client.List(t.Context(), list))
	for _, b := range list.Items {
		if b.Spec.Reference.Export.Name == widgets.Name {
			require.Equal(t, widgets.Name, b.Name, "one APIBinding of the export, named after it")
		}
	}

	got := widget.NewEmptyInstance().(*unstructured.Unstructured)
	// kcp serves the API again a moment after the new binding took over.
	wait.Eventually(t, func() (bool, string) {
		if err := ws.client.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: "kept"}, got); err != nil {
			if apierrors.IsNotFound(err) && !strings.Contains(err.Error(), "could not find the requested resource") {
				t.Fatalf("the object is gone: %v", err)
			}
			return false, err.Error()
		}
		return true, ""
	}, wait.Timeout, tick, "reading the object after the rename")
	require.Equal(t, uid, got.GetUID(), "the object survived the rename, it was not created again")
	field, _, _ := unstructured.NestedString(got.Object, "spec", "field")
	require.Equal(t, "value", field)
	wait.BindingsSynced(t, ws.client, widgets.Name)
}

// requireNotBound: the settled workspace has no APIBinding of the export.
func requireNotBound(t *testing.T, ws workspace, ref pmcorev1alpha1.ExportReference, why string) {
	t.Helper()
	all, err := wait.CheckBindingsSynced(t.Context(), ws.client)
	require.NoError(t, err)
	for _, b := range all {
		require.NotEqual(t, ref.Name, b.Spec.Reference.Export.Name, "APIBinding %s: %s %s", b.Name, ws.path, why)
	}
}

// f: rules select workspaces by path and by the labels of the APIBinding
// that enrols them.
func TestSelectors(t *testing.T) {
	e := setup(t)
	// in is a child of a workspace the path pattern names, out is not.
	sub, err := e.instance.CreateWorkspace(t.Context(), e.parent.Join("sel-").String(), universal, kcptc.WaitForReachable())
	require.NoError(t, err)
	name := "in-" + rand.String(5)
	e.start(t, sub, name)
	in := e.ready(t, sub, name)
	wait.BindingsSynced(t, in.client)
	out := e.create(t, "out")

	t.Run("by path", func(t *testing.T) {
		widgets := e.export(t, e.parent, "fpwidgets")
		rule := e.rule(t, "f-path", false, pmcorev1alpha1.WorkspaceSelectorTerm{Paths: []string{sub.String() + ":*"}}, widgets)
		requireRules(t, waitManaged(t, in, widgets), rule)

		// out went through the same resyncs.
		time.Sleep(3 * resync)
		requireNotBound(t, out, widgets, "is not a child of "+sub.String())
	})

	t.Run("by label", func(t *testing.T) {
		widgets := e.export(t, e.parent, "flwidgets")
		label := "bindings.test/" + suffix
		rule := e.rule(t, "f-label", false, pmcorev1alpha1.WorkspaceSelectorTerm{
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{label: "gold"}},
		}, widgets)

		// Nobody has the label yet.
		time.Sleep(3 * resync)
		requireNotBound(t, in, widgets, "does not have the label yet")

		// The labels of a workspace, for the rules, are those of the
		// APIBinding that enrols it.
		enrol, err := getBinding(t, in.client, pmcorev1alpha1.BindingsExportName)
		require.NoError(t, err)
		labelled := enrol.DeepCopy()
		labelled.Labels[label] = "gold"
		require.NoError(t, in.client.Patch(t.Context(), labelled, ctrlruntimeclient.MergeFrom(enrol)))
		requireRules(t, waitManaged(t, in, widgets), rule)

		// The controller leaves the label alone.
		enrol, err = getBinding(t, in.client, pmcorev1alpha1.BindingsExportName)
		require.NoError(t, err)
		require.Equal(t, "gold", enrol.Labels[label])

		time.Sleep(3 * resync)
		requireNotBound(t, out, widgets, "does not have the label")
	})
}

// g: a required rule naming an APIExport that does not exist keeps a new
// workspace in Initializing; creating the export releases it.
func TestMissingRequiredExportHoldsWorkspace(t *testing.T) {
	e := setup(t)
	name := "held-" + rand.String(5)
	missing := pmcorev1alpha1.ExportReference{Name: "gwidgets." + suffix + ".bindings.test", Path: e.parent.String()}
	rule := e.rule(t, "g-missing", true, at(e.parent.Join(name)), missing)
	time.Sleep(6 * time.Second) // the controller remembers the rules for a few seconds

	e.start(t, e.parent, name)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		require.NotEqual(t, kcpcorev1alpha1.LogicalClusterPhaseReady, e.phase(t, e.parent, name), "the workspace must not become Ready without its required binding")
		time.Sleep(tick)
	}
	require.Equal(t, kcpcorev1alpha1.LogicalClusterPhaseInitializing, e.phase(t, e.parent, name))
	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, e.parentClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: name}, ws))
	require.Contains(t, ws.Status.Initializers, kcpcorev1alpha1.LogicalClusterInitializer("root:"+pmcorev1alpha1.BindingsWorkspaceTypeName))

	// No APIBinding is there to say why: the rule does.
	found := e.exportsFound(t, rule, metav1.ConditionFalse)
	require.Equal(t, "ExportsNotFound", found.Reason)
	require.Contains(t, found.Message, missing.Path+":"+missing.Name)
	require.Equal(t, kcpcorev1alpha1.LogicalClusterPhaseInitializing, e.phase(t, e.parent, name))

	created := e.export(t, e.parent, "gwidgets")
	require.Equal(t, missing, created)
	held := e.ready(t, e.parent, name)
	requireRules(t, waitManaged(t, held, missing), rule)
	e.exportsFound(t, rule, metav1.ConditionTrue)
}

// exportsFound waits until the ExportsFound condition of the rule has the
// status, and returns it. The controller brings the conditions of the rules
// up to date every 30s, and remembers that an APIExport is missing for 15s.
func (e *env) exportsFound(t *testing.T, rule *pmcorev1alpha1.APIBindingRule, status metav1.ConditionStatus) metav1.Condition {
	t.Helper()
	got := &pmcorev1alpha1.APIBindingRule{}
	var cond *metav1.Condition
	wait.Eventually(t, func() (bool, string) {
		if err := e.platform.SystemClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: rule.Name}, got); err != nil {
			return false, err.Error()
		}
		cond = meta.FindStatusCondition(got.Status.Conditions, pmcorev1alpha1.APIBindingRuleExportsFound)
		if cond == nil || cond.Status != status {
			return false, wait.Conditions(got.Status.Conditions)
		}
		return true, ""
	}, settle, tick, "condition %s of APIBindingRule %s should be %s", pmcorev1alpha1.APIBindingRuleExportsFound, rule.Name, status)
	require.True(t, meta.IsStatusConditionTrue(got.Status.Conditions, pmcorev1alpha1.APIBindingRuleValid), "the rule is valid, whether or not its exports exist")
	return *cond
}

// h: a settled workspace is left alone: a resync writes nothing.
func TestNoChurn(t *testing.T) {
	e := setup(t)
	ws := e.create(t, "churn")
	widgets := e.export(t, e.parent, "hwidgets")
	e.rule(t, "h-churn", true, at(ws.path), widgets)
	waitManaged(t, ws, widgets)

	type version struct {
		generation      int64
		resourceVersion string
	}
	snapshot := func() map[string]version {
		out := map[string]version{}
		list := &kcpapisv1alpha2.APIBindingList{}
		require.NoError(t, ws.client.List(t.Context(), list))
		for _, b := range list.Items {
			require.Equal(t, "true", b.Labels[pmcorev1alpha1.ManagedBindingLabel], b.Name)
			out[b.Name] = version{b.Generation, b.ResourceVersion}
		}
		return out
	}

	// kcp may still be writing the status of a binding that just bound:
	// wait for two snapshots a resync apart to agree, then hold it to that.
	var before map[string]version
	wait.Eventually(t, func() (bool, string) {
		first := snapshot()
		time.Sleep(resync)
		before = snapshot()
		if fmt.Sprint(first) != fmt.Sprint(before) {
			return false, fmt.Sprintf("still changing: %v -> %v", first, before)
		}
		return true, ""
	}, settle, tick, "the workspace should settle")
	require.Len(t, before, 2, "the enrolment binding and the binding of the rule: %v", before)

	for i := range 4 {
		time.Sleep(resync)
		require.Equal(t, before, snapshot(), "after %d resync periods nothing was written", i+1)
	}
}
