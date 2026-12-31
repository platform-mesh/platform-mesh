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

// Package apibindings binds the exports of an Account's kind
// (accountkinds) in the Account's workspace, on new and existing
// workspaces alike.
package apibindings

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"go.platform-mesh.io/account-operator/pkg/clusteredname"
	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"
	"go.platform-mesh.io/apis/static-assets/accountkinds"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
	"go.platform-mesh.io/golang-commons/controller/lifecycle/ratelimiter"
	"go.platform-mesh.io/subroutines"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	kcptenancyv1alpha1 "github.com/kcp-dev/sdk/apis/tenancy/v1alpha1"
)

var _ subroutines.Processor = (*Subroutine)(nil)

const Name = "APIBindingsSubroutine"

// Subroutine binds the exports of the Account's kind in its workspace and
// waits until they are bound. A binding that exists for an export (one the
// WorkspaceType made, under a generated name) counts; exports that are not
// installed are left out. It never deletes a binding: one that drops out of
// a kind stays.
type Subroutine struct {
	mgr     mcmanager.Manager
	kinds   map[string]accountkinds.Kind
	limiter workqueue.TypedRateLimiter[*pmcorev1alpha1.Account]
}

func New(mgr mcmanager.Manager, kinds map[string]accountkinds.Kind) (*Subroutine, error) {
	rl, err := ratelimiter.NewObjectRateLimiter[*pmcorev1alpha1.Account](ratelimiter.NewConfig())
	if err != nil {
		return nil, fmt.Errorf("creating RateLimiter: %w", err)
	}
	return &Subroutine{mgr: mgr, kinds: kinds, limiter: rl}, nil
}

func (s *Subroutine) GetName() string { return Name }

func (s *Subroutine) Process(ctx context.Context, obj ctrlruntimeclient.Object) (subroutines.Result, error) {
	account := obj.(*pmcorev1alpha1.Account)
	kind, ok := s.kinds[string(account.Spec.Type)]
	if !ok {
		return subroutines.OK(), nil
	}

	cn := clusteredname.MustGetClusteredName(ctx, obj)
	parent, err := s.mgr.GetCluster(ctx, multicluster.ClusterName(cn.ClusterID.String()))
	if err != nil {
		return subroutines.OK(), err
	}
	ws := &kcptenancyv1alpha1.Workspace{}
	if err := parent.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: account.Name}, ws); err != nil {
		if apierrors.IsNotFound(err) {
			return subroutines.StopWithRequeue(s.limiter.When(account), "Workspace not found yet"), nil
		}
		return subroutines.OK(), err
	}
	if ws.Spec.Cluster == "" {
		return subroutines.StopWithRequeue(s.limiter.When(account), "Workspace not scheduled yet"), nil
	}
	// Reachable once the workspace is bound to core (its WorkspaceType's
	// one default binding).
	wsCluster, err := s.mgr.GetCluster(ctx, multicluster.ClusterName(ws.Spec.Cluster))
	if err != nil {
		return subroutines.StopWithRequeue(s.limiter.When(account), "Workspace not reachable yet"), nil //nolint:nilerr // not engaged yet
	}
	cl := wsCluster.GetClient()

	var bindings kcpapisv1alpha2.APIBindingList
	if err := cl.List(ctx, &bindings); err != nil {
		return subroutines.OK(), fmt.Errorf("listing APIBindings: %w", err)
	}
	var pending []string
	for _, export := range kind.Exports {
		if b := bindingFor(bindings.Items, export); b != nil {
			if b.Status.Phase != kcpapisv1alpha2.APIBindingPhaseBound {
				pending = append(pending, export.Export)
			}
			continue
		}
		created, err := s.bind(ctx, cl, export)
		if err != nil {
			return subroutines.OK(), err
		}
		if created {
			pending = append(pending, export.Export)
		}
	}
	if len(pending) > 0 {
		sort.Strings(pending)
		return subroutines.StopWithRequeue(s.limiter.When(account), "APIBindings not bound yet: "+strings.Join(pending, ", ")), nil
	}
	s.limiter.Forget(account)
	return subroutines.OK(), nil
}

// bindingFor returns the binding of the export, whatever its name.
func bindingFor(bindings []kcpapisv1alpha2.APIBinding, export pmbootstrap.ExportReference) *kcpapisv1alpha2.APIBinding {
	for i, b := range bindings {
		ref := b.Spec.Reference.Export
		if ref != nil && ref.Name == export.Export && ref.Path == export.Path {
			return &bindings[i]
		}
	}
	return nil
}

// bind creates the binding of the export, accepting its permission claims.
// It returns false for an export that is not installed.
func (s *Subroutine) bind(ctx context.Context, cl ctrlruntimeclient.Client, export pmbootstrap.ExportReference) (bool, error) {
	var claims []kcpapisv1alpha2.AcceptablePermissionClaim
	if export.Path == pmbootstrap.SystemWorkspace {
		system, err := s.mgr.GetCluster(ctx, multicluster.ClusterName(export.Path))
		if err != nil {
			return false, fmt.Errorf("getting %s: %w", export.Path, err)
		}
		apiExport := &kcpapisv1alpha2.APIExport{}
		if err := system.GetClient().Get(ctx, ctrlruntimeclient.ObjectKey{Name: export.Export}, apiExport); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, fmt.Errorf("getting APIExport %s: %w", export.Export, err)
		}
		claims = acceptAll(apiExport)
	}
	// The exports of kcp in root (tenancy, topology) claim nothing.
	binding := &kcpapisv1alpha2.APIBinding{
		ObjectMeta: metav1.ObjectMeta{Name: export.Export},
		Spec: kcpapisv1alpha2.APIBindingSpec{
			Reference: kcpapisv1alpha2.BindingReference{
				Export: &kcpapisv1alpha2.ExportBindingReference{Path: export.Path, Name: export.Export},
			},
			PermissionClaims: claims,
		},
	}
	if err := cl.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		return false, fmt.Errorf("creating APIBinding %s: %w", export.Export, err)
	}
	return true, nil
}

// acceptAll accepts every permission claim of the export, with the
// export's default selector where it has one.
func acceptAll(export *kcpapisv1alpha2.APIExport) []kcpapisv1alpha2.AcceptablePermissionClaim {
	out := make([]kcpapisv1alpha2.AcceptablePermissionClaim, 0, len(export.Spec.PermissionClaims))
	for _, claim := range export.Spec.PermissionClaims {
		selector := kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true}
		if claim.DefaultSelector != nil {
			selector = *claim.DefaultSelector
		}
		out = append(out, kcpapisv1alpha2.AcceptablePermissionClaim{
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
	return out
}
