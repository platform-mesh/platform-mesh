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

package migrations

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/golang-commons/context/keys"
	"go.platform-mesh.io/platform-mesh-operator/pkg/subroutines/mocks"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

func stampedLogicalCluster(stamps ...kcpcorev1alpha1.LogicalClusterInitializer) *kcpcorev1alpha1.LogicalCluster {
	terminators := make([]kcpcorev1alpha1.LogicalClusterTerminator, len(stamps))
	for i, s := range stamps {
		terminators[i] = kcpcorev1alpha1.LogicalClusterTerminator(s)
	}
	return &kcpcorev1alpha1.LogicalCluster{
		ObjectMeta: metav1.ObjectMeta{Name: kcpcorev1alpha1.LogicalClusterName},
		Spec:       kcpcorev1alpha1.LogicalClusterSpec{Initializers: stamps, Terminators: terminators},
		Status:     kcpcorev1alpha1.LogicalClusterStatus{Initializers: stamps, Terminators: terminators},
	}
}

func accountWithFinalizers(name string, finalizers ...string) *pmcorev1alpha1.Account {
	return &pmcorev1alpha1.Account{ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: finalizers}}
}

// stampsOf returns the initializers and terminators of the LogicalCluster,
// which spec and status must agree on.
func stampsOf(t *testing.T, cl ctrlruntimeclient.Client) ([]kcpcorev1alpha1.LogicalClusterInitializer, []kcpcorev1alpha1.LogicalClusterTerminator) {
	t.Helper()
	var lc kcpcorev1alpha1.LogicalCluster
	require.NoError(t, cl.Get(t.Context(), types.NamespacedName{Name: kcpcorev1alpha1.LogicalClusterName}, &lc))
	require.Equal(t, lc.Spec.Initializers, lc.Status.Initializers)
	require.Equal(t, lc.Spec.Terminators, lc.Status.Terminators)
	return lc.Spec.Initializers, lc.Spec.Terminators
}

func TestComponentsOffWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(t.Context(), keys.LoggerCtxKey, testLogger(t))

	const (
		openfga  kcpcorev1alpha1.LogicalClusterInitializer = "root:openfga"
		keycloak kcpcorev1alpha1.LogicalClusterInitializer = "root:keycloak"
		other    kcpcorev1alpha1.LogicalClusterInitializer = "root:other"
	)

	orgs := keycloakMigrationClient(
		readyWorkspace("acme"), accountWithFinalizers("acme", "openfga.platform-mesh.io/account", "keycloak.platform-mesh.io/org"),
		readyWorkspace("globex"), accountWithFinalizers("globex"),
	)
	acme := keycloakMigrationClient(stampedLogicalCluster(openfga, keycloak, other),
		// Handed over.
		readyWorkspace("team"), accountWithFinalizers("team", "openfga.platform-mesh.io/account"),
		// Not yet: the pm-openfga-operator has not seen the Account.
		readyWorkspace("waiting"), accountWithFinalizers("waiting"),
		// The Account is gone; the workspace must not hang.
		readyWorkspace("orphan"),
	)
	team := keycloakMigrationClient(stampedLogicalCluster(openfga, keycloak))
	waiting := keycloakMigrationClient(stampedLogicalCluster(openfga))
	orphan := keycloakMigrationClient(stampedLogicalCluster(openfga))
	globex := keycloakMigrationClient(stampedLogicalCluster(openfga, keycloak))

	root := keycloakMigrationClient(
		&kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "openfga"}},
		&kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "keycloak"}},
	)

	helper := new(mocks.KcpHelper)
	for path, cl := range map[string]ctrlruntimeclient.Client{
		rootPath:                 root,
		orgsPath:                 orgs,
		"root:orgs:acme":         acme,
		"root:orgs:acme:team":    team,
		"root:orgs:acme:waiting": waiting,
		"root:orgs:acme:orphan":  orphan,
		"root:orgs:globex":       globex,
	} {
		helper.EXPECT().NewKcpClient(mock.Anything, path).Return(cl, nil).Maybe()
	}

	run := func() {
		require.NoError(t, componentsOffWorkspaces{}.Run(ctx, Deps{KcpHelper: helper, Config: &rest.Config{}, Instance: &pmcorev1alpha1.PlatformMesh{}}))
	}
	run()

	init, term := stampsOf(t, acme)
	assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{other}, init, "both handed over, the rest kept")
	assert.Equal(t, []kcpcorev1alpha1.LogicalClusterTerminator{"root:other"}, term)

	init, _ = stampsOf(t, team)
	assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{keycloak}, init, "keycloak worked for organizations only")

	init, _ = stampsOf(t, waiting)
	assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{openfga}, init, "kept until the Account holds the finalizer")

	init, _ = stampsOf(t, orphan)
	assert.Empty(t, init, "taken off when the Account is gone")

	init, _ = stampsOf(t, globex)
	assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{openfga, keycloak}, init)

	// "waiting" and globex still carry root:openfga, globex root:keycloak.
	typeExists := func(name string) bool {
		return root.Get(t.Context(), types.NamespacedName{Name: name}, &kcptenancyv1alpha1.WorkspaceType{}) == nil
	}
	assert.True(t, typeExists("openfga"), "kept while workspaces carry its stamp")
	assert.True(t, typeExists("keycloak"), "kept while workspaces carry its stamp")

	// Idempotent.
	run()
	init, _ = stampsOf(t, acme)
	assert.Equal(t, []kcpcorev1alpha1.LogicalClusterInitializer{other}, init)
}

// Once no workspace carries a component's stamp, its WorkspaceType goes.
func TestComponentsOffWorkspaces_DeletesTypes(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(t.Context(), keys.LoggerCtxKey, testLogger(t))

	root := keycloakMigrationClient(
		&kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "openfga"}},
		&kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: "keycloak"}},
	)
	orgs := keycloakMigrationClient(readyWorkspace("acme"), accountWithFinalizers("acme", "openfga.platform-mesh.io/account"))
	acme := keycloakMigrationClient(stampedLogicalCluster("root:openfga", "root:keycloak"))
	helper := new(mocks.KcpHelper)
	helper.EXPECT().NewKcpClient(mock.Anything, rootPath).Return(root, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, orgsPath).Return(orgs, nil)
	helper.EXPECT().NewKcpClient(mock.Anything, "root:orgs:acme").Return(acme, nil)

	require.NoError(t, componentsOffWorkspaces{}.Run(ctx, Deps{KcpHelper: helper, Config: &rest.Config{}, Instance: &pmcorev1alpha1.PlatformMesh{}}))

	err := root.Get(t.Context(), types.NamespacedName{Name: "openfga"}, &kcptenancyv1alpha1.WorkspaceType{})
	assert.True(t, apierrors.IsNotFound(err), "no workspace carries root:openfga any more")
	assert.NoError(t, root.Get(t.Context(), types.NamespacedName{Name: "keycloak"}, &kcptenancyv1alpha1.WorkspaceType{}), "acme still waits for the pm-keycloak-operator")
}
