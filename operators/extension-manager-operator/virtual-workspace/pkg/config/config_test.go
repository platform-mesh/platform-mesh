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

package config

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

func TestNewDefaults(t *testing.T) {
	t.Parallel()

	cfg := New()

	// The label the ContentConfigurations of the components carry.
	require.Equal(t, "ui.platform-mesh.io/entity", cfg.EntityLabel)
	require.Equal(t, "ui.platform-mesh.io/content-for", cfg.ContentForLabel)
	require.Equal(t, "main", cfg.MainEntityName)
	require.Equal(t, "core_platform-mesh_io_account", cfg.AccountEntityName)
	// What the extension-manager-operator installs into kcp.
	require.Regexp(t, `^v[0-9]+-[0-9a-f]+\.contentconfigurations\.ui\.platform-mesh\.io$`, cfg.ResourceSchemaName)
	require.Equal(t, "root:platform-mesh-system", cfg.ResourceSchemaWorkspace)
}

func TestAddFlagsParsesValues(t *testing.T) {
	t.Parallel()

	cfg := New()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	cfg.AddFlags(fs)

	err := fs.Parse([]string{
		"--entity-label=custom.entity/label",
		"--content-for-label=custom.content/for",
		"--main-entity-name=home",
		"--account-entity-name=core_platform-mesh_io_customer",
		"--resource-schema-name=v1.contentconfigurations.ui.platform-mesh.io",
		"--resource-schema-workspace=root:orgs",
	})
	require.NoError(t, err)

	require.Equal(t, "custom.entity/label", cfg.EntityLabel)
	require.Equal(t, "custom.content/for", cfg.ContentForLabel)
	require.Equal(t, "home", cfg.MainEntityName)
	require.Equal(t, "core_platform-mesh_io_customer", cfg.AccountEntityName)
	require.Equal(t, "v1.contentconfigurations.ui.platform-mesh.io", cfg.ResourceSchemaName)
	require.Equal(t, "root:orgs", cfg.ResourceSchemaWorkspace)
	require.Empty(t, fs.Args())
}
