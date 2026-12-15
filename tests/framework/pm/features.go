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

package pm

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// A Feature is a part of Platform Mesh an installation may have or leave
// out. A test that needs one says so with Require (or a scenario of the
// upgrade test with its Requires), and is skipped on an installation
// without it. The features are read off the installation (DetectFeatures),
// so the same tests run on every shape of it, each where it applies.
type Feature string

const (
	// WithKeycloak: Keycloak is the identity provider, with a realm per
	// organization, and pm-keycloak-operator serves invites. Off with the
	// feature toggle feature-disable-keycloak.
	WithKeycloak Feature = "keycloak"
	// WithDex: Dex with static users is the identity provider, one issuer
	// for all organizations. It has no invites and no user management.
	WithDex Feature = "dex"
	// WithOpenFGA: OpenFGA authorizes the requests to the workspaces of
	// organizations and accounts. Off with feature-disable-openfga.
	WithOpenFGA Feature = "openfga"
	// WithIAMService: the IAM service is deployed, which hands out and
	// lists the roles of an account.
	WithIAMService Feature = "iam-service"
)

// The feature toggles of the PlatformMesh object that leave a backend out.
const (
	disableKeycloakToggle = "feature-disable-keycloak"
	disableOpenFGAToggle  = "feature-disable-openfga"
)

// The Deployments in Namespace that are there only with their feature, by
// the name of their chart.
var featureDeployments = map[Feature]string{
	WithDex:        "dex",
	WithIAMService: "iam-service",
}

// Features is the set of features of an installation.
type Features map[Feature]bool

// Has reports whether every one of want is there.
func (f Features) Has(want ...Feature) bool {
	return len(f.Missing(want...)) == 0
}

// Missing returns those of want that are not there.
func (f Features) Missing(want ...Feature) []Feature {
	var missing []Feature
	for _, feature := range want {
		if !f[feature] {
			missing = append(missing, feature)
		}
	}
	return missing
}

// String lists the features that are there, sorted.
func (f Features) String() string {
	var names []string
	for feature, on := range f {
		if on {
			names = append(names, string(feature))
		}
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}

// DetectFeatures reads the features of the installation in the cluster of
// kube: Keycloak and OpenFGA from the feature toggles of the PlatformMesh
// object, Dex and the IAM service from their Deployments.
func DetectFeatures(ctx context.Context, kube *rest.Config) (Features, error) {
	cl, err := NewClient(kube)
	if err != nil {
		return nil, err
	}
	mesh, err := GetPlatformMesh(ctx, cl)
	if err != nil {
		return nil, err
	}
	deployments := &appsv1.DeploymentList{}
	if err := cl.List(ctx, deployments, ctrlruntimeclient.InNamespace(Namespace)); err != nil {
		return nil, fmt.Errorf("listing the Deployments in %s: %w", Namespace, err)
	}
	return featuresOf(mesh, deployments.Items), nil
}

// featuresOf are the features of an installation with the PlatformMesh
// object mesh and the deployments in Namespace.
func featuresOf(mesh *pmcorev1alpha1.PlatformMesh, deployments []appsv1.Deployment) Features {
	toggles := map[string]bool{}
	for _, toggle := range mesh.Spec.FeatureToggles {
		toggles[toggle.Name] = true
	}
	features := Features{
		WithKeycloak: !toggles[disableKeycloakToggle],
		WithOpenFGA:  !toggles[disableOpenFGAToggle],
	}
	for feature, name := range featureDeployments {
		features[feature] = slices.ContainsFunc(deployments, func(d appsv1.Deployment) bool {
			// Charts name a Deployment after the chart, or prefix it
			// with the release (common.entity.name), and label it
			// either way.
			return d.Name == name || strings.HasSuffix(d.Name, "-"+name) ||
				d.Labels["app"] == name || d.Labels["app.kubernetes.io/name"] == name
		})
	}
	return features
}

// FeaturesOf is DetectFeatures for the installation.
func FeaturesOf(ctx context.Context, inst Installation) (Features, error) {
	kube, err := inst.Kube(ctx)
	if err != nil {
		return nil, err
	}
	return DetectFeatures(ctx, kube)
}

// Require skips t unless the installation has every one of want, and
// returns the features it has. inst nil is the installation of the e2e
// environment (Kube).
//
//	func TestInvites(t *testing.T) {
//		pm.Require(t, nil, pm.WithKeycloak)
//		...
//	}
func Require(t testing.TB, inst Installation, want ...Feature) Features {
	t.Helper()
	var (
		features Features
		err      error
	)
	if inst == nil {
		features, err = DetectFeatures(t.Context(), Kube(t))
	} else {
		features, err = FeaturesOf(t.Context(), inst)
	}
	require.NoError(t, err, "detecting the features of the installation")
	if missing := features.Missing(want...); len(missing) != 0 {
		t.Skipf("needs %v; the installation has %s", missing, features)
	}
	return features
}
