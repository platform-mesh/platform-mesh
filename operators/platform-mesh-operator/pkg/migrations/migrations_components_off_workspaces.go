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
	"slices"
	"strings"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	gcerrors "go.platform-mesh.io/golang-commons/errors"
	"go.platform-mesh.io/golang-commons/logger"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	kcpcorev1alpha1 "github.com/kcp-dev/sdk/apis/core/v1alpha1"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

// componentHandOver is a component that worked for workspaces as their
// initializer and terminator and works for their Accounts now: it keeps a
// finalizer on the Account.
type componentHandOver struct {
	// stamp is the initializer and terminator kcp stamped on the
	// LogicalClusters of the workspaces, such as "root:openfga".
	stamp kcpcorev1alpha1.LogicalClusterInitializer
	// finalizer is the component's finalizer on the Account.
	finalizer string
	// orgsOnly: the component worked for organization workspaces only.
	orgsOnly bool
}

// rootPath is the workspace of the components' WorkspaceTypes.
const rootPath = "root"

var handOvers = []componentHandOver{
	{stamp: "root:openfga", finalizer: "openfga.platform-mesh.io/account"},
	{stamp: "root:keycloak", finalizer: "keycloak.platform-mesh.io/org", orgsOnly: true},
}

// componentsOffWorkspaces hands the work of the pm-openfga-operator and the
// pm-keycloak-operator over from the workspaces to their Accounts. kcp
// stamped their initializer and terminator on every workspace created
// before; nothing serves them anymore, so a workspace still initializing
// would never be Ready and one being deleted would never be gone. Each is
// taken off once the Account holds the component's finalizer, so the
// component cleans up when the Account is deleted; or once the Account is
// gone, when there is nothing left to hand over to and the workspace must
// not hang. Once no workspace carries a component's stamp any more, its
// WorkspaceType (root:openfga, root:keycloak) is deleted too.
//
// TODO: delete this migration (and its entry in New) once v27.x is released.
// It is needed once per installation, on the upgrade to the release that
// moved the components onto Accounts: a workspace it handed over is like a
// new one from then on. Only upgrades from the latest release are supported,
// so every installation that reaches a release after v27.x has run it. The
// removals scenario of tests/upgrade fails while it has not finished (the
// component WorkspaceTypes are still there).
type componentsOffWorkspaces struct{}

func (componentsOffWorkspaces) Name() string { return "components-off-workspaces" }

func (m componentsOffWorkspaces) Run(ctx context.Context, deps Deps) error {
	log := logger.LoadLoggerFromContext(ctx).ChildLogger("migration", m.Name())
	// The stamps some workspace still carries, because its Account does
	// not hold the component's finalizer yet.
	pending := map[kcpcorev1alpha1.LogicalClusterInitializer]bool{}
	if err := m.walk(ctx, deps, orgsPath, true, pending, log); err != nil {
		return err
	}

	root, err := deps.KcpHelper.NewKcpClient(deps.Config, rootPath)
	if err != nil {
		return gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", rootPath)
	}
	for _, h := range handOvers {
		if pending[h.stamp] {
			log.Debug().Str("stamp", string(h.stamp)).Msg("workspaces still carry the stamp, keeping its WorkspaceType")
			continue
		}
		_, name, _ := strings.Cut(string(h.stamp), ":")
		if err := root.Delete(ctx, &kcptenancyv1alpha1.WorkspaceType{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil && !apierrors.IsNotFound(err) {
			return gcerrors.Wrap(err, "Failed to delete WorkspaceType %s", h.stamp)
		}
	}
	return nil
}

// walk hands over the workspaces in the workspace at path and below; orgs
// says whether they are organizations.
func (m componentsOffWorkspaces) walk(ctx context.Context, deps Deps, path string, orgs bool, pending map[kcpcorev1alpha1.LogicalClusterInitializer]bool, log *logger.Logger) error {
	parent, err := deps.KcpHelper.NewKcpClient(deps.Config, path)
	if err != nil {
		return gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", path)
	}
	var children kcptenancyv1alpha1.WorkspaceList
	if err := parent.List(ctx, &children); err != nil {
		// root:orgs may not exist yet on a fresh install, an account may
		// serve no Workspaces (no tenancy binding): nothing below it.
		return nil //nolint:nilerr
	}
	for _, ws := range children.Items {
		childPath := path + ":" + ws.Name
		if ws.Status.Phase == "" {
			continue
		}
		account := &pmcorev1alpha1.Account{}
		accountGone := false
		if err := parent.Get(ctx, types.NamespacedName{Name: ws.Name}, account); err != nil {
			if !apierrors.IsNotFound(err) {
				return gcerrors.Wrap(err, "Failed to get Account %s in %s", ws.Name, path)
			}
			accountGone = true
		}
		var off []kcpcorev1alpha1.LogicalClusterInitializer
		for _, h := range handOvers {
			if h.orgsOnly && !orgs {
				continue
			}
			if accountGone || controllerutil.ContainsFinalizer(account, h.finalizer) {
				off = append(off, h.stamp)
			} else {
				pending[h.stamp] = true
			}
		}
		if len(off) > 0 {
			child, err := deps.KcpHelper.NewKcpClient(deps.Config, childPath)
			if err != nil {
				return gcerrors.Wrap(err, "Failed to create kcp client for %s workspace", childPath)
			}
			if err := takeOff(ctx, child, off); err != nil {
				return gcerrors.Wrap(err, "Failed to take the component initializers and terminators off %s", childPath)
			}
			log.Debug().Str("workspace", childPath).Msg("workspace checked")
		}
		if ws.Status.Phase == kcpcorev1alpha1.LogicalClusterPhaseReady {
			if err := m.walk(ctx, deps, childPath, false, pending, log); err != nil {
				return err
			}
		}
	}
	return nil
}

// takeOff removes the stamps from the initializers and terminators of the
// LogicalCluster, in spec and status: kcp copies them to the status at
// creation and goes by the status.
func takeOff(ctx context.Context, cl ctrlruntimeclient.Client, stamps []kcpcorev1alpha1.LogicalClusterInitializer) error {
	var lc kcpcorev1alpha1.LogicalCluster
	if err := cl.Get(ctx, types.NamespacedName{Name: kcpcorev1alpha1.LogicalClusterName}, &lc); err != nil {
		return gcerrors.Wrap(err, "Failed to get LogicalCluster")
	}
	terminators := make([]kcpcorev1alpha1.LogicalClusterTerminator, len(stamps))
	for i, s := range stamps {
		terminators[i] = kcpcorev1alpha1.LogicalClusterTerminator(s)
	}

	specInit, specTerm := without(lc.Spec.Initializers, stamps), without(lc.Spec.Terminators, terminators)
	if len(specInit) != len(lc.Spec.Initializers) || len(specTerm) != len(lc.Spec.Terminators) {
		patch := ctrlruntimeclient.MergeFrom(lc.DeepCopy())
		lc.Spec.Initializers, lc.Spec.Terminators = specInit, specTerm
		if err := cl.Patch(ctx, &lc, patch); err != nil {
			return gcerrors.Wrap(err, "Failed to patch the spec of the LogicalCluster")
		}
	}
	statusInit, statusTerm := without(lc.Status.Initializers, stamps), without(lc.Status.Terminators, terminators)
	if len(statusInit) != len(lc.Status.Initializers) || len(statusTerm) != len(lc.Status.Terminators) {
		patch := ctrlruntimeclient.MergeFrom(lc.DeepCopy())
		lc.Status.Initializers, lc.Status.Terminators = statusInit, statusTerm
		if err := cl.Status().Patch(ctx, &lc, patch); err != nil {
			return gcerrors.Wrap(err, "Failed to patch the status of the LogicalCluster")
		}
	}
	return nil
}

func without[T comparable](in, drop []T) []T {
	return slices.DeleteFunc(slices.Clone(in), func(v T) bool { return slices.Contains(drop, v) })
}
