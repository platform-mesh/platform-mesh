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
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericiooptions"
)

func TestAuthorizationBackendFor(t *testing.T) {
	// The chart of this checkout, so that the detection follows it.
	helm, err := newHelmClient("", namespace)
	require.NoError(t, err)
	supported, err := helm.defaultValues("../../../../charts/"+operatorChart, "")
	require.NoError(t, err)
	kubeInstalled := map[string]any{"platformMesh": map[string]any{"authorization": map[string]any{"backend": "kube"}}}

	for _, tc := range []struct {
		name, requested     string
		installed, defaults map[string]any
		want, wantErr       string
	}{
		{name: "new installation defaults to openfga", defaults: supported, want: "openfga"},
		{name: "new kube installation", requested: "kube", defaults: supported, want: "kube"},
		{name: "openfga with charts without the field", requested: "openfga", defaults: map[string]any{}, want: "openfga"},
		{name: "kube with charts without platformMesh", requested: "kube", defaults: map[string]any{}, wantErr: "use a newer version"},
		{name: "kube with charts without authorization", requested: "kube", defaults: map[string]any{"platformMesh": map[string]any{}}, wantErr: "use a newer version"},
		{name: "keeps kube", installed: kubeInstalled, defaults: supported, want: "kube"},
		{name: "keeps openfga", installed: map[string]any{}, defaults: supported, want: "openfga"},
		{name: "same backend again", requested: "kube", installed: kubeInstalled, defaults: supported, want: "kube"},
		{name: "refuses kube over openfga", requested: "kube", installed: map[string]any{}, defaults: supported, wantErr: "cannot be switched to kube"},
		{name: "refuses openfga over kube", requested: "openfga", installed: kubeInstalled, defaults: supported, wantErr: "cannot be switched to openfga"},
		{name: "refuses to downgrade kube", installed: kubeInstalled, defaults: map[string]any{}, wantErr: "use a newer version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
			o.AuthorizationBackend = tc.requested
			got, err := o.authorizationBackendFor(tc.installed, tc.defaults, "26.11.0")
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestWithAuthorization(t *testing.T) {
	o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
	o.AuthorizationBackend = "openfga"
	assert.Nil(t, o.withAuthorization(operatorValues{}).PlatformMesh)

	o.AuthorizationBackend = "kube"
	for name, in := range map[string]operatorValues{
		"alone":    {},
		"with dex": {PlatformMesh: &platformMeshValues{ExtraFeatureToggles: []string{disableKeycloakToggle}}},
	} {
		t.Run(name, func(t *testing.T) {
			toggles := in.PlatformMesh != nil
			values, err := helmValues(o.withAuthorization(in))
			require.NoError(t, err)
			backend, _, _ := unstructured.NestedString(values, "platformMesh", "authorization", "backend")
			assert.Equal(t, "kube", backend)
			_, found, _ := unstructured.NestedStringSlice(values, "platformMesh", "extraFeatureToggles")
			assert.Equal(t, toggles, found)
		})
	}
}

func TestValidateAuthorizationBackend(t *testing.T) {
	for backend, valid := range map[string]bool{"": true, "openfga": true, "kube": true, "rbac": false} {
		o := NewOptions(genericiooptions.NewTestIOStreamsDiscard())
		o.AuthorizationBackend = backend
		require.NoError(t, o.Complete(nil, nil))
		if valid {
			assert.NoError(t, o.Validate(), backend)
		} else {
			assert.ErrorContains(t, o.Validate(), "--authorization-backend")
		}
	}
}
