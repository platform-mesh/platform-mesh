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
	"cmp"
	"slices"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	"k8s.io/apimachinery/pkg/api/equality"

	kcpapisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
)

// claimKey identifies a permission claim: a binding has at most one claim
// per group, resource and identity.
type claimKey struct {
	group, resource, identityHash string
}

func keyOf(c kcpapisv1alpha2.PermissionClaim) claimKey {
	return claimKey{group: c.Group, resource: c.Resource, identityHash: c.IdentityHash}
}

// desiredClaims returns the permission claims an APIBinding of the export
// has to carry for what the rules ask: the existing claims, with every claim
// the rules accept set to Accepted. Claims the rules say nothing about, and
// the selector of a claim that is there already (it is immutable), stay as
// they are. A claim the rules list but the export does not have is left
// out: kcp would reject it.
func desiredClaims(w Wanted, export *kcpapisv1alpha2.APIExport, existing []kcpapisv1alpha2.AcceptablePermissionClaim) []kcpapisv1alpha2.AcceptablePermissionClaim {
	out := make([]kcpapisv1alpha2.AcceptablePermissionClaim, 0, len(existing)+len(export.Spec.PermissionClaims))
	for _, c := range existing {
		out = append(out, *c.DeepCopy())
	}

	for _, exportClaim := range export.Spec.PermissionClaims {
		verbs, accepted := acceptedVerbs(w, exportClaim)
		if !accepted {
			continue
		}
		claim := kcpapisv1alpha2.PermissionClaim{
			GroupResource: exportClaim.GroupResource,
			Verbs:         verbs,
			IdentityHash:  exportClaim.IdentityHash,
		}
		i := slices.IndexFunc(out, func(c kcpapisv1alpha2.AcceptablePermissionClaim) bool {
			return keyOf(c.PermissionClaim) == keyOf(claim)
		})
		if i >= 0 {
			out[i].Verbs = verbs
			out[i].State = kcpapisv1alpha2.ClaimAccepted
			continue
		}
		// As kcp does for the default APIBindings of a WorkspaceType: the
		// default selector of the export, or everything.
		selector := kcpapisv1alpha2.PermissionClaimSelector{MatchAll: true}
		if exportClaim.DefaultSelector != nil {
			selector = *exportClaim.DefaultSelector.DeepCopy()
		}
		out = append(out, kcpapisv1alpha2.AcceptablePermissionClaim{
			ScopedPermissionClaim: kcpapisv1alpha2.ScopedPermissionClaim{PermissionClaim: claim, Selector: selector},
			State:                 kcpapisv1alpha2.ClaimAccepted,
		})
	}
	return out
}

// acceptedVerbs says whether the rules accept the claim of the export, and
// with which verbs.
func acceptedVerbs(w Wanted, exportClaim kcpapisv1alpha2.PermissionClaim) ([]string, bool) {
	if w.AcceptAll {
		return slices.Clone(exportClaim.Verbs), true
	}
	i := slices.IndexFunc(w.Claims, func(c pmcorev1alpha1.PermissionClaim) bool {
		return c.Group == exportClaim.Group && c.Resource == exportClaim.Resource &&
			(c.IdentityHash == "" || c.IdentityHash == exportClaim.IdentityHash)
	})
	if i < 0 {
		return nil, false
	}
	if len(w.Claims[i].Verbs) > 0 {
		return slices.Clone(w.Claims[i].Verbs), true
	}
	return slices.Clone(exportClaim.Verbs), true
}

// claimsEqual compares permission claims without regard to their order or
// to the order of their verbs.
func claimsEqual(a, b []kcpapisv1alpha2.AcceptablePermissionClaim) bool {
	if len(a) != len(b) {
		return false
	}
	return equality.Semantic.DeepEqual(normalizedClaims(a), normalizedClaims(b))
}

func normalizedClaims(in []kcpapisv1alpha2.AcceptablePermissionClaim) []kcpapisv1alpha2.AcceptablePermissionClaim {
	out := make([]kcpapisv1alpha2.AcceptablePermissionClaim, 0, len(in))
	for _, c := range in {
		c = *c.DeepCopy()
		slices.Sort(c.Verbs)
		if len(c.Verbs) == 0 {
			c.Verbs = nil
		}
		if len(c.Selector.MatchLabels) == 0 {
			c.Selector.MatchLabels = nil
		}
		if len(c.Selector.MatchExpressions) == 0 {
			c.Selector.MatchExpressions = nil
		}
		out = append(out, c)
	}
	slices.SortFunc(out, func(x, y kcpapisv1alpha2.AcceptablePermissionClaim) int {
		return cmp.Or(
			cmp.Compare(x.Group, y.Group),
			cmp.Compare(x.Resource, y.Resource),
			cmp.Compare(x.IdentityHash, y.IdentityHash),
		)
	})
	return out
}
