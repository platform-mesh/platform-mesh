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

package pins_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"go.platform-mesh.io/platform-mesh/hack/release/releaseutils"
)

// repoRoot is the repository root relative to this package.
const repoRoot = "../.."

// shippedProfile is the profile the operator tests and the e2e suite use.
const shippedProfile = "operators/platform-mesh-operator/pkg/subroutines/testdata/default-profile.yaml"

// valuePins are versions written in chart values or the shipped profile that
// must equal a third_party constructor resource version (<dir>/<resource>).
var valuePins = []struct {
	file string
	path string // dotted path in the YAML document
	pin  string
}{
	{"charts/infra/values.yaml", "kcp.image.tag", "kcp/image"},
	{"charts/platform-mesh-operator/values.yaml", "services.openfga.values.image.tag", "openfga/image"},
	{shippedProfile, "components.services.openfga.values.image.tag", "openfga/image"},
	{shippedProfile, "components.services.infra.values.kcp.image.tag", "kcp/image"},
}

// prerequisitesPins maps a dependency of the prerequisites chart to the
// third_party constructor resource that pins the same chart.
var prerequisitesPins = map[string]string{
	"cert-manager":   "cert-manager/chart",
	"traefik":        "traefik/chart",
	"traefik-crds":   "traefik/crds",
	"cloudnative-pg": "cloudnative-pg/chart",
}

// prerequisitesReferences maps a dependency of the prerequisites chart to a
// componentReference of the root constructor with the same version. Those
// components are published elsewhere and only referenced here.
var prerequisitesReferences = map[string]string{
	"etcd-druid": "etcd-druid",
}

// prerequisitesBootstrap are dependencies of the prerequisites chart that
// install the delivery machinery itself and therefore cannot come from OCM.
var prerequisitesBootstrap = map[string]bool{
	"flux2":           true,
	"ocm-k8s-toolkit": true,
}

func TestValuePinsMatchConstructors(t *testing.T) {
	t.Parallel()
	pins := thirdPartyPins(t)

	for _, tc := range valuePins {
		want, ok := pins[tc.pin]
		require.True(t, ok, "%s: no third_party resource %q", tc.file, tc.pin)
		doc := loadYAML(t, tc.file)
		got := lookup(t, tc.file, doc, tc.path)
		require.Equal(t, want, got, "%s: %s pins %s, third_party/%s has %s", tc.file, tc.path, got, tc.pin, want)
	}
}

func TestPrerequisitesDependenciesMatchConstructors(t *testing.T) {
	t.Parallel()
	pins := thirdPartyPins(t)
	refs := rootReferences(t)

	var chart struct {
		Dependencies []struct {
			Name       string `yaml:"name"`
			Alias      string `yaml:"alias"`
			Version    string `yaml:"version"`
			Repository string `yaml:"repository"`
		} `yaml:"dependencies"`
	}
	const file = "charts/platform-mesh-prerequisites/Chart.yaml"
	require.NoError(t, yaml.Unmarshal(read(t, file), &chart))

	for _, dep := range chart.Dependencies {
		name := dep.Name
		if dep.Alias != "" {
			name = dep.Alias
		}
		switch {
		case strings.HasPrefix(dep.Repository, "file://"):
			// Built from this repository, versioned with the release.
		case prerequisitesBootstrap[name]:
		case prerequisitesPins[name] != "":
			want, ok := pins[prerequisitesPins[name]]
			require.True(t, ok, "%s: no third_party resource %q for dependency %s", file, prerequisitesPins[name], name)
			require.Equal(t, want, dep.Version, "%s: dependency %s is %s, third_party/%s has %s", file, name, dep.Version, prerequisitesPins[name], want)
		case prerequisitesReferences[name] != "":
			want, ok := refs[prerequisitesReferences[name]]
			require.True(t, ok, "%s: no componentReference %q in component-constructor.yaml for dependency %s", file, prerequisitesReferences[name], name)
			require.Equal(t, want, dep.Version, "%s: dependency %s is %s, component-constructor.yaml references %s", file, name, dep.Version, want)
		default:
			t.Errorf("%s: dependency %s is not covered by this test; add it to prerequisitesPins, prerequisitesReferences or prerequisitesBootstrap", file, name)
		}
	}
}

// thirdPartyPins returns every resource version of third_party/*/component-constructor.yaml
// keyed <dir>/<resource>.
func thirdPartyPins(t *testing.T) map[string]string {
	t.Helper()
	constructors, err := filepath.Glob(filepath.Join(repoRoot, "third_party", "*", "component-constructor.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, constructors, "no third_party constructors found")

	pins := map[string]string{}
	for _, path := range constructors {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		constructor, err := releaseutils.ParseOCMConstructor(data)
		require.NoError(t, err, path)
		dir := filepath.Base(filepath.Dir(path))
		for _, c := range constructor.Components {
			for _, r := range c.Resources {
				pins[dir+"/"+r.Name] = r.Version
			}
		}
	}
	return pins
}

// rootReferences returns the componentReferences of the root constructor
// keyed by reference name.
func rootReferences(t *testing.T) map[string]string {
	t.Helper()
	constructor, err := releaseutils.ParseOCMConstructor(read(t, "component-constructor.yaml"))
	require.NoError(t, err)
	refs := map[string]string{}
	for _, c := range constructor.Components {
		for _, r := range c.References {
			refs[r.Name] = r.Version
		}
	}
	return refs
}

func read(t *testing.T, file string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, file))
	require.NoError(t, err)
	return data
}

// loadYAML parses a YAML file. A ConfigMap carrying a profile is unwrapped to
// the profile document itself.
func loadYAML(t *testing.T, file string) map[string]any {
	t.Helper()
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(read(t, file), &doc), file)
	if doc["kind"] == "ConfigMap" {
		data, _ := doc["data"].(map[string]any)
		profile, ok := data["profile.yaml"].(string)
		require.True(t, ok, "%s: ConfigMap without a profile.yaml key", file)
		doc = nil
		require.NoError(t, yaml.Unmarshal([]byte(profile), &doc), file)
	}
	return doc
}

// lookup returns the scalar at a dotted path.
func lookup(t *testing.T, file string, doc map[string]any, path string) string {
	t.Helper()
	var cur any = doc
	for key := range strings.SplitSeq(path, ".") {
		m, ok := cur.(map[string]any)
		require.True(t, ok, "%s: %s is not a map at %q", file, path, key)
		cur, ok = m[key]
		require.True(t, ok, "%s: %s does not exist (missing %q)", file, path, key)
	}
	s, ok := cur.(string)
	require.True(t, ok, "%s: %s is not a string: %v", file, path, cur)
	return s
}
