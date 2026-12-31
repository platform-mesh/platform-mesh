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

package accountkinds

import (
	"testing"

	"github.com/stretchr/testify/assert"

	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"
)

func TestAll(t *testing.T) {
	kinds := All()

	exports := func(kind string) []string {
		var out []string
		for _, e := range kinds[kind].Exports {
			out = append(out, e.Export)
		}
		return out
	}
	// Components add theirs; nothing is bound twice.
	assert.ElementsMatch(t, []string{"core.platform-mesh.io", "ui.platform-mesh.io", "tenancy.kcp.io", "topology.kcp.io", "keycloak.platform-mesh.io", "terminal.platform-mesh.io"}, exports(Account))
	assert.ElementsMatch(t, []string{"core.platform-mesh.io", "ui.platform-mesh.io", "tenancy.kcp.io", "topology.kcp.io", "keycloak.platform-mesh.io", "terminal.platform-mesh.io"}, exports(Org))
	assert.ElementsMatch(t, []string{"core.platform-mesh.io", "providers.platform-mesh.io", "ui.platform-mesh.io", "provider-openfga.platform-mesh.io"}, exports(Provider))

	assert.True(t, MayHold(kinds, Org, Provider))
	assert.True(t, MayHold(kinds, Account, Account))
	assert.False(t, MayHold(kinds, Provider, Account), "providers are leaves")
	assert.False(t, MayHold(kinds, "unknown", Account))
}

func TestComposeIgnoresUnknownKinds(t *testing.T) {
	kinds := Compose([]pmbootstrap.Component{{AccountKinds: map[string][]pmbootstrap.ExportReference{"nope": {Core}}}})
	assert.NotContains(t, kinds, "nope")
}
