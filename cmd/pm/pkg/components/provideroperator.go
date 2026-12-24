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

package components

import (
	"context"

	providerresources "go.platform-mesh.io/apis/static-assets/resources/provider-operator"
	"go.platform-mesh.io/provider-operator/pkg/app"
	"go.platform-mesh.io/provider-operator/pkg/config"
)

const ProviderOperatorName = "provider-operator"

const (
	providersExport   = "providers.platform-mesh.io"
	connectionsExport = "connections.providers.platform-mesh.io"
)

func ProviderOperator() Component {
	return Component{
		Name:      ProviderOperatorName,
		Resources: providerresources.Resources,
		Bindings:  []string{providersExport, connectionsExport},
		// The Connection schema is in Resources; its export is curated by hand.
		Manifests: []string{
			"01-platform-mesh-system/apiexport-connections.providers.platform-mesh.io.yaml",
		},
		Run: func(ctx context.Context, env Env) error {
			log, err := newLogger(ProviderOperatorName, env.LogLevel)
			if err != nil {
				return err
			}
			cfg := config.NewOperatorConfig()
			cfg.Providers.APIExportEndpointSliceName = providersExport
			cfg.Connection.Enabled = true
			// Local agent servers are on private addresses.
			cfg.Connection.AllowPrivateAddresses = true
			cfg.Connection.APIExportEndpointSliceName = connectionsExport
			cfg.Providers.KubeconfigServerURL = env.Config.Host
			return app.Run(ctx, env.ConfigFor(env.Platform.System), cfg, app.Deps{Log: log, Common: quietCommon()})
		},
	}
}
