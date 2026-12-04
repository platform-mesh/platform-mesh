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

package connection

import (
	"testing"

	"go.platform-mesh.io/provider-operator/internal/config"

	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

func TestLogicalClusterName(t *testing.T) {
	cases := []struct {
		name string
		in   multicluster.ClusterName
		want string
	}{
		{"prefixed", multicluster.ClusterName(config.ConnectionProviderName + config.ProviderSeparator + "2abc3def"), "2abc3def"},
		{"unprefixed", "2abc3def", "2abc3def"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := logicalClusterName(tc.in); got != tc.want {
				t.Errorf("logicalClusterName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
