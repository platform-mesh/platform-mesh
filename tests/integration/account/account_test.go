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

package account

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/account-operator/pkg/app"
	"go.platform-mesh.io/account-operator/pkg/config"
	"go.platform-mesh.io/account-operator/pkg/subroutines/manageaccountinfo"
	"go.platform-mesh.io/account-operator/pkg/subroutines/workspace"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	accountresources "go.platform-mesh.io/apis/static-assets/resources/account-operator"
	platformmeshconfig "go.platform-mesh.io/golang-commons/config"
	"go.platform-mesh.io/golang-commons/logger"
	"go.platform-mesh.io/platform-mesh/tests/framework/fixtures"
	"go.platform-mesh.io/platform-mesh/tests/framework/kcp"
	"go.platform-mesh.io/platform-mesh/tests/framework/manager"
	"go.platform-mesh.io/platform-mesh/tests/framework/scheme"
	"go.platform-mesh.io/platform-mesh/tests/framework/wait"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/yaml"

	kcptc "github.com/kcp-dev/kcp-testcontainers"
	"github.com/kcp-dev/multicluster-provider/apiexport"
	pathaware "github.com/kcp-dev/multicluster-provider/path-aware"
	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"github.com/kcp-dev/sdk/apis/core"
	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"

	_ "embed"
)

const (
	defaultTestTimeout  = 15 * time.Second
	defaultTickInterval = 250 * time.Millisecond
	defaultOrg          = "default"
	coreExport          = "core.platform-mesh.io"
)

// defaultOrgYAML is the "default" org Account the scenarios create their
// accounts in.
//
//go:embed testdata/account-root-org.yaml
var defaultOrgYAML []byte

// env is what the scenarios share: the orgs workspace and the workspace of
// the default org.
type env struct {
	orgs, defaultOrg ctrlruntimeclient.Client
	// client returns a client for the workspace at path.
	client func(t *testing.T, path string) ctrlruntimeclient.Client
	// defaultOrgPath is the path of the default org's workspace.
	defaultOrgPath string
}

func TestAccount(t *testing.T) {
	e := setup(t)

	t.Run("AddingFinalizer", func(t *testing.T) { testAddingFinalizer(t, e) })
	t.Run("WorkspaceCreation", func(t *testing.T) { testWorkspaceCreation(t, e) })
	t.Run("AccountInfoCreationForOrganization", func(t *testing.T) { testAccountInfoCreationForOrganization(t, e) })
	t.Run("WorkspaceFinalizerRemovesWorkspace", func(t *testing.T) { testWorkspaceFinalizerRemovesWorkspace(t, e) })
	t.Run("KindBindings", func(t *testing.T) { testKindBindings(t, e) })
	t.Run("ProviderAccount", func(t *testing.T) { testProviderAccount(t, e) })
}

// setup builds the platform-mesh-system tree, runs the account-operator
// against it the way cmd/ does (path-aware provider on
// :root:platform-mesh-system, app.SetupControllers) and creates the default
// org.
func setup(t *testing.T) *env {
	t.Helper()
	kcpEnv, err := kcp.Default(t.Context())
	require.NoError(t, err)
	s := scheme.New(t, pmcorev1alpha1.AddToScheme)

	p := fixtures.Install(t, kcpEnv,
		fixtures.WithScheme(s),
		fixtures.WithResources(accountresources.Resources, "*.yaml"),
		// Bound in platform-mesh-system so kcp serves the export's endpoint
		// slice the operator's provider watches.
		fixtures.WithBindings(coreExport),
		fixtures.WithOrgs(),
	)

	logConfig := logger.DefaultConfig()
	logConfig.NoJSON = true
	logConfig.Name = "account-operator"
	logConfig.Level = "debug"
	log, err := logger.New(logConfig)
	require.NoError(t, err)

	mgr := newManager(t, kcpEnv, p, s, log)

	cfg := config.OperatorConfig{}
	cfg.Subroutines.Workspace.Enabled = true
	cfg.Subroutines.AccountInfo.Enabled = true
	cfg.Subroutines.WorkspaceType.Enabled = true
	cfg.Subroutines.APIBindings.Enabled = true
	cfg.Kcp.ProviderWorkspace = core.RootCluster.Path().String()
	require.NoError(t, app.SetupControllers(mgr, cfg, app.Deps{Log: log, Common: &platformmeshconfig.CommonServiceConfig{}}))
	manager.Start(t, mgr)

	acc := &pmcorev1alpha1.Account{}
	require.NoError(t, yaml.Unmarshal(defaultOrgYAML, acc))
	require.NoError(t, p.OrgsClient.Create(t.Context(), acc))
	// The account controller creates the org's workspace and binds the
	// exports of the org kind in it; the Account is Ready once they are.
	wait.WorkspaceReady(t, p.OrgsClient, defaultOrg)
	wait.Eventually(t, func() (bool, string) {
		org := &pmcorev1alpha1.Account{}
		if err := p.OrgsClient.Get(t.Context(), ctrlruntimeclient.ObjectKey{Name: defaultOrg}, org); err != nil {
			return false, err.Error()
		}
		return meta.IsStatusConditionTrue(org.Status.Conditions, "Ready"), fmt.Sprintf("%v", org.Status.Conditions)
	}, defaultTestTimeout*2, defaultTickInterval, "org %s should be Ready", defaultOrg)

	client := func(t *testing.T, path string) ctrlruntimeclient.Client {
		t.Helper()
		cl, err := kcpEnv.Client(path, ctrlruntimeclient.Options{Scheme: s})
		require.NoError(t, err)
		return cl
	}
	defaultOrgPath := p.Orgs.Join(defaultOrg).String()
	return &env{
		orgs:           p.OrgsClient,
		defaultOrg:     client(t, defaultOrgPath),
		client:         client,
		defaultOrgPath: defaultOrgPath,
	}
}

// newManager builds the manager as cmd/ does: golang-commons' path-aware
// provider over the core.platform-mesh.io endpoint slice in
// platform-mesh-system, rather than framework/manager's apiexport providers.
func newManager(t *testing.T, kcpEnv *kcptc.Instance, p *fixtures.Platform, s *runtime.Scheme, log *logger.Logger) mcmanager.Manager {
	t.Helper()
	cfg := kcpEnv.RESTConfig(p.System.String())

	providerLog := log.ComponentLogger("apiexport_provider").Logr()
	provider, err := pathaware.New(cfg, coreExport, apiexport.Options{
		Scheme: s,
		Log:    &providerLog,
	})
	require.NoError(t, err)

	mgr, err := mcmanager.New(cfg, provider, mcmanager.Options{
		Scheme:      s,
		Metrics:     metricsserver.Options{BindAddress: "0"},
		BaseContext: t.Context,
	})
	require.NoError(t, err)
	return mgr
}

func testAddingFinalizer(t *testing.T, e *env) {
	ctx := t.Context()
	accountName := "test-account-finalizer"
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: accountName},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
	}
	require.NoError(t, e.orgs.Create(ctx, account))

	created := &pmcorev1alpha1.Account{}
	wait.Until(t, func() bool {
		err := e.orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, created)
		return err == nil && len(created.Finalizers) == 2
	}, defaultTestTimeout*2, defaultTickInterval, "condition not met")

	assert.ElementsMatch(t, []string{"workspacetype.core.platform-mesh.io/finalizer", "account.core.platform-mesh.io/finalizer"}, created.Finalizers)
}

func testWorkspaceCreation(t *testing.T, e *env) {
	ctx := t.Context()
	accountName := "test-account-ws-creation"
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: accountName},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeAccount},
	}
	require.NoError(t, e.defaultOrg.Create(ctx, account))

	wait.Eventually(t, func() (bool, string) {
		ws := &kcptenancyv1alpha1.Workspace{}
		if err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, ws); err != nil {
			acc := &pmcorev1alpha1.Account{}
			_ = e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, acc)
			return false, fmt.Sprintf("%v; Account conditions: %v", err, acc.Status.Conditions)
		}
		return ws.Status.Phase == kcpcorev1alpha1.LogicalClusterPhaseReady, fmt.Sprintf("Workspace is %q", ws.Status.Phase)
	}, defaultTestTimeout, defaultTickInterval, "Workspace %s should be Ready", accountName)

	updated := &pmcorev1alpha1.Account{}
	wait.Until(t, func() bool {
		if err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, updated); err != nil {
			return false
		}
		return meta.IsStatusConditionTrue(updated.Status.Conditions, workspace.WorkspaceSubroutineName)
	}, defaultTestTimeout, defaultTickInterval, "condition not met")

	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, ws))
	assert.Equal(t, accountName, ws.Name)
	require.NotNil(t, ws.Spec.Type)
	assert.Equal(t, kcptenancyv1alpha1.WorkspaceTypeName(defaultOrg+"-workspace"), ws.Spec.Type.Name)

	assert.True(t, meta.IsStatusConditionPresentAndEqual(updated.Status.Conditions, workspace.WorkspaceSubroutineName, metav1.ConditionTrue))
	cond := meta.FindStatusCondition(updated.Status.Conditions, workspace.WorkspaceSubroutineName)
	require.NotNil(t, cond)
	assert.Equal(t, "Complete", cond.Reason)
}

func testAccountInfoCreationForOrganization(t *testing.T, e *env) {
	ctx := t.Context()
	accountName := "test-org-account"
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: accountName},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeOrg},
	}
	require.NoError(t, e.orgs.Create(ctx, account))

	wait.Until(t, func() bool {
		created := &pmcorev1alpha1.Account{}
		if err := e.orgs.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, created); err != nil {
			return false
		}
		return meta.IsStatusConditionTrue(created.Status.Conditions, manageaccountinfo.ManageAccountInfoSubroutineName)
	}, defaultTestTimeout, defaultTickInterval, "condition not met")

	// As in the original suite, this reads the AccountInfo of the default
	// org's workspace.
	wait.Until(t, func() bool {
		info := &pmcorev1alpha1.AccountInfo{}
		if err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: manageaccountinfo.DefaultAccountInfoName}, info); err != nil {
			return false
		}
		return info.Spec.Account.Type == pmcorev1alpha1.AccountTypeOrg
	}, defaultTestTimeout, defaultTickInterval, "condition not met")
}

func testWorkspaceFinalizerRemovesWorkspace(t *testing.T, e *env) {
	ctx := t.Context()
	accountName := "test-workspace-finalizer"
	account := &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: accountName},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeAccount},
	}
	require.NoError(t, e.defaultOrg.Create(ctx, account))

	wait.Eventually(t, func() (bool, string) {
		err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, &kcptenancyv1alpha1.Workspace{})
		if err != nil {
			return false, err.Error()
		}
		return true, ""
	}, defaultTestTimeout, defaultTickInterval, "Workspace %s should be created", accountName)

	wait.Eventually(t, func() (bool, string) {
		created := &pmcorev1alpha1.Account{}
		if err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, created); err != nil {
			return false, err.Error()
		}
		return meta.IsStatusConditionPresentAndEqual(created.GetConditions(), "Ready", metav1.ConditionTrue), "Account not Ready"
	}, defaultTestTimeout, defaultTickInterval, "Account %s should be Ready", accountName)

	require.NoError(t, e.defaultOrg.Delete(ctx, account))

	// The operator's part: its finalizer deletes the Workspace.
	wait.Eventually(t, func() (bool, string) {
		ws := &kcptenancyv1alpha1.Workspace{}
		err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, ws)
		switch {
		case apierrors.IsNotFound(err):
			return true, ""
		case err != nil:
			return false, err.Error()
		case ws.DeletionTimestamp != nil:
			return true, ""
		default:
			return false, "Workspace not being deleted"
		}
	}, defaultTestTimeout, defaultTickInterval, "Workspace %s should be deleted by the finalizer", accountName)

	// kcp's part: tearing the logical cluster down takes longer on the kcp
	// shared with the other suites.
	wait.Eventually(t, func() (bool, string) {
		err := e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: accountName}, &kcptenancyv1alpha1.Workspace{})
		switch {
		case apierrors.IsNotFound(err):
			return true, ""
		case err != nil:
			return false, err.Error()
		default:
			return false, "Workspace still exists"
		}
	}, wait.Timeout, defaultTickInterval, "Workspace %s should be gone", accountName)
}

// readyAccount creates the Account in the workspace of cl and waits until it
// is Ready, then returns a client for its workspace at path.
func readyAccount(t *testing.T, e *env, cl ctrlruntimeclient.Client, path, name string, accountType pmcorev1alpha1.AccountType) ctrlruntimeclient.Client {
	t.Helper()
	ctx := t.Context()
	creator := "creator@example.com"
	require.NoError(t, cl.Create(ctx, &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       pmcorev1alpha1.AccountSpec{Type: accountType, Creator: &creator},
	}))
	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		if err := cl.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, acc); err != nil {
			return false, err.Error()
		}
		if meta.IsStatusConditionTrue(acc.Status.Conditions, "Ready") {
			return true, ""
		}
		return false, fmt.Sprintf("Account not Ready: %v", acc.Status.Conditions)
	}, defaultTestTimeout*2, defaultTickInterval, "Account %s should be Ready", name)
	return e.client(t, path+":"+name)
}

// boundExports returns the exports bound in the workspace of cl.
func boundExports(t *testing.T, cl ctrlruntimeclient.Client) []string {
	t.Helper()
	var bindings kcpapisv1alpha2.APIBindingList
	require.NoError(t, cl.List(t.Context(), &bindings))
	var out []string
	for _, b := range bindings.Items {
		if b.Spec.Reference.Export != nil && b.Status.Phase == kcpapisv1alpha2.APIBindingPhaseBound {
			out = append(out, b.Spec.Reference.Export.Name)
		}
	}
	return out
}

// testKindBindings: the workspace of an account gets the exports of its
// kind that are installed (core, tenancy and topology here), from the
// account-operator, not from its WorkspaceType, which binds core only.
func testKindBindings(t *testing.T, e *env) {
	ws := readyAccount(t, e, e.defaultOrg, e.defaultOrgPath, "test-kind-bindings", pmcorev1alpha1.AccountTypeAccount)
	assert.ElementsMatch(t, []string{"core.platform-mesh.io", "tenancy.kcp.io", "topology.kcp.io"}, boundExports(t, ws))
}

// testProviderAccount: a provider Account's workspace is of the flat type of
// its organization, has the exports of the provider kind and no tenancy, and
// an Account in it gets no workspace: providers hold no Accounts.
func testProviderAccount(t *testing.T, e *env) {
	ctx := t.Context()
	name := "test-provider-account"
	provider := readyAccount(t, e, e.defaultOrg, e.defaultOrgPath, name, pmcorev1alpha1.AccountTypeProvider)

	ws := &kcptenancyv1alpha1.Workspace{}
	require.NoError(t, e.defaultOrg.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, ws))
	assert.Equal(t, kcptenancyv1alpha1.WorkspaceTypeName(defaultOrg+"-workspace"), ws.Spec.Type.Name)
	// providers.platform-mesh.io and ui.platform-mesh.io are not installed
	// in this suite.
	assert.ElementsMatch(t, []string{"core.platform-mesh.io"}, boundExports(t, provider))

	info := &pmcorev1alpha1.AccountInfo{}
	require.NoError(t, provider.Get(ctx, ctrlruntimeclient.ObjectKey{Name: manageaccountinfo.DefaultAccountInfoName}, info))
	assert.Equal(t, pmcorev1alpha1.AccountTypeProvider, info.Spec.Account.Type)

	creator := "creator@example.com"
	require.NoError(t, provider.Create(ctx, &pmcorev1alpha1.Account{
		ObjectMeta: metav1.ObjectMeta{Name: "nested"},
		Spec:       pmcorev1alpha1.AccountSpec{Type: pmcorev1alpha1.AccountTypeAccount, Creator: &creator},
	}))
	wait.Eventually(t, func() (bool, string) {
		acc := &pmcorev1alpha1.Account{}
		if err := provider.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "nested"}, acc); err != nil {
			return false, err.Error()
		}
		c := meta.FindStatusCondition(acc.Status.Conditions, workspace.WorkspaceSubroutineName)
		if c != nil && c.Status == metav1.ConditionFalse && strings.Contains(c.Message, "cannot hold") {
			return true, ""
		}
		return false, fmt.Sprintf("conditions: %v", acc.Status.Conditions)
	}, defaultTestTimeout, defaultTickInterval, "the nested Account should be refused")
	err := provider.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "nested"}, &kcptenancyv1alpha1.Workspace{})
	assert.True(t, err != nil, "no workspace may be created in a provider")
}
