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

package quickstart

import (
	"fmt"

	pmauthorization "go.platform-mesh.io/apis/authorization"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// authorizationValuesKey is the value of the operator chart, below
// platformMeshValuesKey, that sets spec.authorization of the PlatformMesh
// resource. Charts without it always install OpenFGA.
const authorizationValuesKey = "authorization"

// resolveAuthorizationBackend settles o.AuthorizationBackend for installing src.
func (o *Options) resolveAuthorizationBackend(helm *helmClient, src *source) error {
	last, err := helm.lastRelease(operatorChart)
	if err != nil {
		return err
	}
	var installed map[string]any
	if last != nil {
		// Never nil for an existing release: that means a new installation.
		installed = map[string]any{}
		if last.Config != nil {
			installed = last.Config
		}
	}
	defaults, err := helm.defaultValues(src.operator, src.chartVersion)
	if err != nil {
		return err
	}
	o.AuthorizationBackend, err = o.authorizationBackendFor(installed, defaults, src.version)
	return err
}

// authorizationBackendFor returns the backend to install. An installation
// keeps the backend it has; a new one gets the requested one, or OpenFGA.
//
// installed are the operator chart's values of the existing installation, nil
// if there is none. defaults are the values the chart to install comes with.
func (o *Options) authorizationBackendFor(installed, defaults map[string]any, version string) (string, error) {
	backend := o.AuthorizationBackend
	if installed != nil {
		current, _, err := unstructured.NestedString(installed, platformMeshValuesKey, authorizationValuesKey, "backend")
		if err != nil {
			return "", fmt.Errorf("reading the authorization backend of the installation: %w", err)
		}
		if current == "" {
			current = string(pmauthorization.BackendOpenFGA)
		}
		if backend != "" && backend != current {
			// The operator refuses the change too, but only after the upgrade.
			return "", fmt.Errorf("the installation uses the %s authorization backend and cannot be switched to %s: remove it first with \"pmctl quickstart delete --name %s\"", current, backend, o.Name)
		}
		backend = current
	}
	if backend == "" {
		backend = string(pmauthorization.BackendOpenFGA)
	}

	if backend == string(pmauthorization.BackendKube) {
		_, supported, err := unstructured.NestedFieldNoCopy(defaults, platformMeshValuesKey, authorizationValuesKey)
		if err != nil || !supported {
			return "", fmt.Errorf("the charts of Platform Mesh %s cannot install the %s authorization backend: use a newer version", version, backend)
		}
	}
	return backend, nil
}

// withAuthorization adds the authorization backend to the operator chart's
// values. OpenFGA is what the chart installs by itself.
func (o *Options) withAuthorization(values operatorValues) operatorValues {
	if o.AuthorizationBackend != string(pmauthorization.BackendKube) {
		return values
	}
	if values.PlatformMesh == nil {
		values.PlatformMesh = &platformMeshValues{}
	}
	values.PlatformMesh.Authorization = &authorizationValues{Backend: o.AuthorizationBackend}
	return values
}
