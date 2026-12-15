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
	"testing"

	"github.com/stretchr/testify/assert"

	pmcorev1alpha1 "go.platform-mesh.io/apis/core/v1alpha1"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestFeaturesOf(t *testing.T) {
	mesh := func(toggles ...string) *pmcorev1alpha1.PlatformMesh {
		m := &pmcorev1alpha1.PlatformMesh{}
		for _, name := range toggles {
			m.Spec.FeatureToggles = append(m.Spec.FeatureToggles, pmcorev1alpha1.FeatureToggle{Name: name})
		}
		return m
	}
	deployment := func(name string, labels map[string]string) appsv1.Deployment {
		return appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}}
	}

	for _, tc := range []struct {
		name        string
		mesh        *pmcorev1alpha1.PlatformMesh
		deployments []appsv1.Deployment
		want        []Feature
		wantNot     []Feature
	}{
		{
			name:        "keycloak, as installed by default",
			mesh:        mesh("feature-accounts-in-accounts"),
			deployments: []appsv1.Deployment{deployment("iam-service", nil), deployment("portal", nil)},
			want:        []Feature{WithKeycloak, WithOpenFGA, WithIAMService},
			wantNot:     []Feature{WithDex},
		},
		{
			name:        "dex, as tilt --with=dex and quickstart --idp=dex install it",
			mesh:        mesh("feature-disable-keycloak"),
			deployments: []appsv1.Deployment{deployment("dex", nil)},
			want:        []Feature{WithDex, WithOpenFGA},
			wantNot:     []Feature{WithKeycloak, WithIAMService},
		},
		{
			name: "deployments named otherwise, found by their label or release prefix",
			mesh: mesh("feature-disable-openfga"),
			deployments: []appsv1.Deployment{
				deployment("identity", map[string]string{"app.kubernetes.io/name": "dex"}),
				deployment("platform-mesh-iam-service", nil),
			},
			want:    []Feature{WithDex, WithKeycloak, WithIAMService},
			wantNot: []Feature{WithOpenFGA},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := featuresOf(tc.mesh, tc.deployments)
			assert.True(t, got.Has(tc.want...), "has %s", got)
			assert.ElementsMatch(t, tc.wantNot, got.Missing(append(tc.want, tc.wantNot...)...), "has %s", got)
		})
	}
}

func TestFeaturesString(t *testing.T) {
	assert.Equal(t, "dex,openfga", Features{WithOpenFGA: true, WithDex: true, WithKeycloak: false}.String())
	assert.Empty(t, Features{}.Missing())
}
