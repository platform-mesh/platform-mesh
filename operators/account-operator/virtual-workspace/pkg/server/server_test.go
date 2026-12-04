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

package server

import (
	"testing"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
)

// validOptions are the defaults with what has no default.
func validOptions() *Options {
	o := NewOptions()
	o.EndpointBase = "https://kcp.example.com/clusters/"
	o.APIExportEndpointSlice = "aggregate.access.platform-mesh.io"
	return o
}

func TestValidateEndpointBase(t *testing.T) {
	o := NewOptions()
	if err := o.Validate(); err == nil {
		t.Error("expected error without --endpoint-base")
	}
	o.EndpointBase = "kcp.example.com/clusters/"
	if err := o.Validate(); err == nil {
		t.Error("expected error for an --endpoint-base that is not an absolute URL")
	}
	if err := validOptions().Validate(); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGroupAuthorizer(t *testing.T) {
	a := pathScopedAuthorizer(debugGraphPath, groupAuthorizer([]string{"system:kcp:admin"}))

	for _, tc := range []struct {
		name   string
		path   string
		groups []string
		want   authorizer.Decision
	}{
		{name: "admin", path: debugGraphPath, groups: []string{"system:authenticated", "system:kcp:admin"}, want: authorizer.DecisionAllow},
		{name: "any authenticated user", path: debugGraphPath, groups: []string{"system:authenticated"}, want: authorizer.DecisionNoOpinion},
		{name: "admin, other path", path: "/debug/other", groups: []string{"system:kcp:admin"}, want: authorizer.DecisionNoOpinion},
	} {
		got, _, err := a.Authorize(t.Context(), authorizer.AttributesRecord{
			User: &user.DefaultInfo{Name: "alice", Groups: tc.groups},
			Path: tc.path,
		})
		if err != nil || got != tc.want {
			t.Errorf("%s: decision = %v, error %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestValidateProvider(t *testing.T) {
	o := validOptions()
	if o.Provider != ProviderRBAC {
		t.Errorf("default provider = %q, want %q", o.Provider, ProviderRBAC)
	}
	if err := o.Validate(); err != nil {
		t.Errorf("unexpected error for the defaults: %v", err)
	}

	o.Provider = "ldap"
	if err := o.Validate(); err == nil {
		t.Error("expected error for an unknown provider")
	}

	o.APIExportEndpointSlice = ""
	if err := o.Validate(); err == nil {
		t.Error("expected error for the RBAC provider without --apiexport-endpointslice")
	}
	o.APIExportEndpointSlice = "aggregate.access.platform-mesh.io"

	o.Provider = ProviderOpenFGA
	if err := o.Validate(); err == nil {
		t.Error("expected error for the OpenFGA provider without --openfga-addr")
	}
	o.OpenFGA.Addr = "openfga:8081"
	if err := o.Validate(); err == nil {
		t.Error("expected error for the OpenFGA provider without the endpoint slices")
	}

	// kcp is read through both exports.
	o.OpenFGA.AccountsEndpointSlice = "core.platform-mesh.io"
	if err := o.Validate(); err == nil {
		t.Error("expected error for one endpoint slice without the other")
	}
	o.OpenFGA.StoresEndpointSlice = "openfga.platform-mesh.io"
	if err := o.Validate(); err != nil {
		t.Errorf("unexpected error for a configured OpenFGA provider: %v", err)
	}

	// Several providers are merged; each has to be valid and named once.
	for provider, valid := range map[string]bool{
		"rbac,openfga":  true,
		"openfga, rbac": true,
		"rbac,ldap":     false,
		"rbac,rbac":     false,
		"":              false,
		",":             false,
	} {
		o.Provider = provider
		if err := o.Validate(); (err == nil) != valid {
			t.Errorf("--provider=%q: valid = %v, error %v", provider, valid, err)
		}
	}
	o.Provider = "rbac,openfga"
	if got := o.Providers(); len(got) != 2 || got[0] != ProviderRBAC || got[1] != ProviderOpenFGA {
		t.Errorf("Providers() = %v", got)
	}

	o.OpenFGA.OrgsWorkspace = "not a valid path!"
	if err := o.Validate(); err == nil {
		t.Error("expected error for an invalid organizations workspace")
	}
}
