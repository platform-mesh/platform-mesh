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

package v1alpha1

import (
	"testing"

	"github.com/stretchr/testify/require"

	pmauthorization "go.platform-mesh.io/apis/authorization"
)

func TestAuthorizationBackend(t *testing.T) {
	for _, tc := range []struct {
		name          string
		authorization *Authorization
		want          pmauthorization.Backend
	}{
		{name: "omitted", want: pmauthorization.BackendOpenFGA},
		{name: "empty", authorization: &Authorization{}, want: pmauthorization.BackendOpenFGA},
		{name: "openfga", authorization: &Authorization{Backend: pmauthorization.BackendOpenFGA}, want: pmauthorization.BackendOpenFGA},
		{name: "kube", authorization: &Authorization{Backend: pmauthorization.BackendKube}, want: pmauthorization.BackendKube},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mesh := PlatformMesh{Spec: PlatformMeshSpec{Authorization: tc.authorization}}
			require.Equal(t, tc.want, mesh.AuthorizationBackend())
		})
	}
}
