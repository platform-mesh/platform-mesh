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

package cmd

import (
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	"go.platform-mesh.io/golang-commons/bootstrap/initcmd"
	"go.platform-mesh.io/pm-openfga-operator/internal/features"
	"go.platform-mesh.io/pm-openfga-operator/pkg/config"
)

func init() {
	cfg := config.NewConfig()
	cmd := initcmd.New(pmopenfgaoperator.Component, func() (map[string]any, error) {
		return map[string]any{
			"externalResourcesEnabled": cfg.FeatureEnabled(features.ExternalResources),
		}, nil
	})
	cfg.FeatureGates.AddFlag(cmd.Flags())
	rootCmd.AddCommand(cmd)
}
