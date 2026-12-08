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

package bootstrap

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const orgType = `apiVersion: tenancy.kcp.io/v1alpha1
kind: WorkspaceType
metadata:
  name: org
spec:
  defaultAPIBindings:
  - export: core.platform-mesh.io
    path: root:platform-mesh-system
`

func file(content string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(content)} }

func configMap(name string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n"
}

func platformFS() fstest.MapFS {
	return fstest.MapFS{
		"workspace-a.yaml":                  file(configMap("root-object")),
		"01-platform-mesh-system/b.yaml":    file(configMap("{{ .name }}")),
		"02-root/workspace-type-org.yaml":   file(orgType),
		"03-orgs/zz-last.yaml":              file(configMap("orgs-object")),
		"01-platform-mesh-system/skip.yaml": file("{{- if .never }}\n" + configMap("never") + "{{- end }}\n"),
	}
}

func walk(t *testing.T, tree fs.FS, data map[string]any) []string {
	t.Helper()
	var got []string
	require.NoError(t, Walk(tree, ".", RootWorkspace, data, func(wsPath, file string, obj *unstructured.Unstructured) error {
		got = append(got, wsPath+" "+file+" "+obj.GetName())
		return nil
	}))
	return got
}

func TestWalkOrderAndWorkspaces(t *testing.T) {
	got := walk(t, platformFS(), map[string]any{"name": "system-object"})
	require.Equal(t, []string{
		"root workspace-a.yaml root-object",
		"root:platform-mesh-system 01-platform-mesh-system/b.yaml system-object",
		// "02-root" under root is root again, after 01.
		"root 02-root/workspace-type-org.yaml org",
		"root:orgs 03-orgs/zz-last.yaml orgs-object",
	}, got, "a file that renders to nothing is skipped")
}

func TestUnion(t *testing.T) {
	lower := fstest.MapFS{"01-ws/a.yaml": file("lower"), "01-ws/c.yaml": file("c"), "top.yaml": file("top")}
	upper := fstest.MapFS{"01-ws/a.yaml": file("upper"), "01-ws/b.yaml": file("b"), "02-other/d.yaml": file("d")}
	u := Union(lower, nil, upper)

	raw, err := fs.ReadFile(u, "01-ws/a.yaml")
	require.NoError(t, err)
	require.Equal(t, "upper", string(raw), "the last layer wins")

	files, err := Files(u, "01-ws")
	require.NoError(t, err)
	require.Equal(t, []string{"a.yaml", "b.yaml", "c.yaml"}, files, "merged and sorted")
	require.Equal(t, []string{"01-ws", "02-other"}, WorkspaceDirs(u, "."))

	matches, err := fs.Glob(u, "*/*.yaml")
	require.NoError(t, err)
	require.Len(t, matches, 4)

	_, err = fs.ReadFile(u, "missing.yaml")
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NoError(t, fstest.TestFS(u, "01-ws/a.yaml", "01-ws/b.yaml", "01-ws/c.yaml", "02-other/d.yaml", "top.yaml"))
}

func TestMemFS(t *testing.T) {
	m := memFS{"02-root/workspace-type-org.yaml": []byte("x"), "top.yaml": []byte("y")}
	require.NoError(t, fstest.TestFS(m, "02-root/workspace-type-org.yaml", "top.yaml"))
}

func components() []Component {
	return []Component{
		{
			Name:      "always",
			Manifests: fstest.MapFS{"01-platform-mesh-system/always.yaml": file(configMap("always"))},
		},
		{
			Name:      "optional",
			Base:      fstest.MapFS{"01-platform-mesh-system/optional-api.yaml": file(configMap("optional-api"))},
			Manifests: fstest.MapFS{"03-orgs/optional.yaml": file(configMap("optional"))},
			WorkspaceTypes: map[string]WorkspaceTypePatch{"org": {
				Extend:                       []TypeReference{{Name: "optional", Path: "root"}},
				DefaultAPIBindings:           []ExportReference{{Export: "optional.platform-mesh.io", Path: SystemWorkspace}, {Export: "core.platform-mesh.io", Path: SystemWorkspace}},
				AuthenticationConfigurations: []string{"optional-authentication"},
			}},
		},
	}
}

func orgOf(t *testing.T, tree fs.FS) map[string]any {
	t.Helper()
	raw, err := fs.ReadFile(tree, "02-root/workspace-type-org.yaml")
	require.NoError(t, err)
	objs, err := Decode(raw)
	require.NoError(t, err)
	require.Len(t, objs, 1)
	spec, _, err := unstructured.NestedMap(objs[0].Object, "spec")
	require.NoError(t, err)
	return spec
}

func TestComposeEnabled(t *testing.T) {
	tree, err := Compose(platformFS(), components(), nil)
	require.NoError(t, err)

	got := walk(t, tree, map[string]any{"name": "system-object"})
	require.Contains(t, got, "root:platform-mesh-system 01-platform-mesh-system/always.yaml always")
	require.Contains(t, got, "root:platform-mesh-system 01-platform-mesh-system/optional-api.yaml optional-api")
	require.Contains(t, got, "root:orgs 03-orgs/optional.yaml optional")

	spec := orgOf(t, tree)
	require.Equal(t, map[string]any{"with": []any{map[string]any{"name": "optional", "path": "root"}}}, spec["extend"])
	require.Equal(t, []any{
		map[string]any{"export": "core.platform-mesh.io", "path": "root:platform-mesh-system"},
		map[string]any{"export": "optional.platform-mesh.io", "path": "root:platform-mesh-system"},
	}, spec["defaultAPIBindings"], "appended after what the type has, nothing twice")
	require.Equal(t, []any{map[string]any{"name": "optional-authentication"}}, spec["authenticationConfigurations"])
}

func TestComposeDisabled(t *testing.T) {
	tree, err := Compose(platformFS(), components(), func(name string) bool { return name != "optional" })
	require.NoError(t, err)

	got := walk(t, tree, map[string]any{"name": "system-object"})
	require.Contains(t, got, "root:platform-mesh-system 01-platform-mesh-system/optional-api.yaml optional-api", "the base stays")
	require.NotContains(t, got, "root:orgs 03-orgs/optional.yaml optional")

	spec := orgOf(t, tree)
	require.NotContains(t, spec, "extend", "absent, not empty: kcp rejects a null extend.with")
	require.NotContains(t, spec, "authenticationConfigurations")
	require.Len(t, spec["defaultAPIBindings"], 1)
}

func TestComposeUnknownWorkspaceType(t *testing.T) {
	_, err := Compose(fstest.MapFS{"a.yaml": file(configMap("a"))}, components(), nil)
	require.ErrorContains(t, err, `patches the WorkspaceType "org"`)
}

func TestSchema(t *testing.T) {
	c := Component{Name: "ui", Manifests: fstest.MapFS{"01-platform-mesh-system/apiexport.yaml": file(`apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: ui.platform-mesh.io
spec:
  permissionClaims:
  - identityHash: {{ .apiExportRootTenancyKcpIoIdentityHash }}
  resources:
  - name: contentconfigurations
    schema: v1-abc.contentconfigurations.ui.platform-mesh.io
`)}}
	name, err := c.Schema("ui.platform-mesh.io", "contentconfigurations")
	require.NoError(t, err)
	require.Equal(t, "v1-abc.contentconfigurations.ui.platform-mesh.io", name)

	_, err = c.Schema("ui.platform-mesh.io", "missing")
	require.Error(t, err)
}

func TestRender(t *testing.T) {
	out, err := Render([]byte("a: {{ .x }}\nb: |\n{{ .pem | indent 2 }}\n"), map[string]any{"x": 1, "pem": "l1\nl2"})
	require.NoError(t, err)
	require.Equal(t, "a: 1\nb: |\n  l1\n  l2\n", string(out))

	_, err = Render([]byte("{{ .missing }}"), map[string]any{}, MissingKeyError())
	require.Error(t, err)
	out, err = Render([]byte("{{ .missing }}"), map[string]any{})
	require.NoError(t, err)
	require.Equal(t, "<no value>", string(out))
}

func TestInitAndWiring(t *testing.T) {
	c := Component{
		Name:      "demo",
		Base:      fstest.MapFS{"workspace-type-demo.yaml": file(configMap("root-type"))},
		Manifests: fstest.MapFS{"03-orgs/binding.yaml": file(configMap("orgs-binding"))},
		Init: fstest.MapFS{
			"01-platform-mesh-system/apiexport.yaml": file(configMap("export")),
			"04-platform-mesh-system/webhook.yaml":   file(configMap("webhook")),
		},
	}
	require.True(t, c.HasInit())
	dirs, err := c.initDirs()
	require.NoError(t, err)
	require.Equal(t, []string{"01-platform-mesh-system", "04-platform-mesh-system"}, dirs)

	// A whole installation holds the init; the wiring of one whose
	// components run their init does not.
	whole, err := Compose(fstest.MapFS{}, []Component{c}, nil)
	require.NoError(t, err)
	require.Len(t, walk(t, whole, nil), 4)
	wiring, err := Compose(fstest.MapFS{}, []Component{c.Wiring()}, nil)
	require.NoError(t, err)
	require.Equal(t, []string{
		"root workspace-type-demo.yaml root-type",
		"root:orgs 03-orgs/binding.yaml orgs-binding",
	}, walk(t, wiring, nil))
	require.False(t, c.Wiring().HasInit())

	// A component writes nowhere but in its own workspace.
	stray := Component{Name: "stray", Init: fstest.MapFS{"03-orgs/binding.yaml": file(configMap("x"))}}
	_, err = stray.initDirs()
	require.ErrorContains(t, err, "init/03-orgs is not a directory of root:platform-mesh-system")
}

func TestReferencedRootIdentities(t *testing.T) {
	fsys := fstest.MapFS{
		"01-platform-mesh-system/export.yaml": {Data: []byte("identityHash: '{{ .apiExportRootTenancyKcpIoIdentityHash }}'\n")},
		"01-platform-mesh-system/plain.yaml":  {Data: []byte("kind: ConfigMap\n")},
		"01-platform-mesh-system/topo.yaml":   {Data: []byte("identityHash: {{.apiExportRootTopologyKcpIoIdentityHash}}\n")},
	}
	keys, err := referencedRootIdentities(fsys)
	require.NoError(t, err)
	require.Equal(t, []RootExport{RootExports[0], RootExports[2]}, keys)

	keys, err = referencedRootIdentities(nil)
	require.NoError(t, err)
	require.Empty(t, keys)
}
