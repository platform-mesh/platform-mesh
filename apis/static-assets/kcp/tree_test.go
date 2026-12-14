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

package kcp

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type combo struct{ keycloak, openfga, terminal bool }

func (c combo) String() string {
	onOff := func(name string, on bool) string {
		if on {
			return name
		}
		return "no" + name
	}
	return strings.Join([]string{onOff("keycloak", c.keycloak), onOff("openfga", c.openfga), onOff("terminal", c.terminal)}, "-")
}

func templateData(c combo) map[string]any {
	return map[string]any{
		"baseDomainPort":                          "portal.example.com:8443",
		"apiExportRootTenancyKcpIoIdentityHash":   "tenancyhash",
		"apiExportRootShardsKcpIoIdentityHash":    "shardshash",
		"apiExportRootTopologyKcpIoIdentityHash":  "topologyhash",
		"registrationAllowed":                     true,
		"welcomeAdditionalRedirectUris":           []string{"https://extra.example.com/callback"},
		"welcomeAdditionalPostLogoutRedirectUris": []string{"https://extra.example.com/logout"},
		"orgsIssuerURL":                           "https://idp.example.com/issuer",
		"orgsAudiences":                           []string{"welcome", "kubectl"},
		"orgsUserClaim":                           "email",
		"orgsUserPrefix":                          "",
		"orgsGroupsClaim":                         "groups",
		"orgsGroupsPrefix":                        "",
		"domainCA":                                "ZG9tYWluLWNh",
		"domainCADec":                             "domain-ca",
		"featureDisableEmailVerification":         false,
		"featureDisableContentConfigurations":     false,
		"featureDisableIDPWebhook":                !c.keycloak,
		"account-operator.webhooks.core.platform-mesh.io.ca-bundle":                        "YWNjb3VudA==",
		"organization-validator.webhooks.core.platform-mesh.io.ca-bundle":                  "b3Jn",
		"identityproviderconfiguration-validator.webhooks.core.platform-mesh.io.ca-bundle": "aWRw",
	}
}

func tree(t *testing.T, c combo) fs.FS {
	t.Helper()
	tree, err := Tree(func(component string) bool {
		switch component {
		case pmkeycloakoperator.Name:
			return c.keycloak
		case pmopenfgaoperator.Name:
			return c.openfga
		case terminalcontrollermanager.Name:
			return c.terminal
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// TestTreeRenders checks that the tree composes and every manifest renders
// and decodes for every combination of the optional components.
func TestTreeRenders(t *testing.T) {
	for _, keycloak := range []bool{true, false} {
		for _, openfga := range []bool{true, false} {
			for _, terminal := range []bool{true, false} {
				c := combo{keycloak, openfga, terminal}
				t.Run(c.String(), func(t *testing.T) {
					objects := 0
					err := pmbootstrap.Walk(tree(t, c), ".", pmbootstrap.RootWorkspace, templateData(c), func(_, file string, obj *unstructured.Unstructured) error {
						if obj.GetKind() == "" || obj.GetName() == "" {
							return fmt.Errorf("%s: object without kind or name", file)
						}
						objects++
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					if objects == 0 {
						t.Fatal("the tree has no objects")
					}
				})
			}
		}
	}
}

// :root:orgs trusts the issuer of the installation whatever identity
// provider it runs with: it is where users list and create organizations.
func TestOrgsAuthenticationInEverySetup(t *testing.T) {
	for _, keycloak := range []bool{true, false} {
		c := combo{keycloak: keycloak, openfga: true}
		t.Run(c.String(), func(t *testing.T) {
			var issuer string
			var referenced bool
			err := pmbootstrap.Walk(tree(t, c), ".", pmbootstrap.RootWorkspace, templateData(c), func(_, _ string, obj *unstructured.Unstructured) error {
				switch {
				case obj.GetKind() == "WorkspaceAuthenticationConfiguration" && obj.GetName() == "orgs-authentication":
					jwt, _, _ := unstructured.NestedSlice(obj.Object, "spec", "jwt")
					if len(jwt) == 1 {
						issuer, _, _ = unstructured.NestedString(jwt[0].(map[string]any), "issuer", "url")
					}
				case obj.GetKind() == "WorkspaceType" && obj.GetName() == "orgs":
					refs, _, _ := unstructured.NestedSlice(obj.Object, "spec", "authenticationConfigurations")
					for _, ref := range refs {
						if ref.(map[string]any)["name"] == "orgs-authentication" {
							referenced = true
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if issuer != "https://idp.example.com/issuer" {
				t.Errorf("orgs-authentication trusts %q", issuer)
			}
			if !referenced {
				t.Error("WorkspaceType orgs does not reference orgs-authentication")
			}
		})
	}
}

// The wiring and what the components install themselves are together the
// whole installation.
func TestWiringAndInit(t *testing.T) {
	initializing := Initializing(nil)
	if len(initializing) == 0 {
		t.Fatal("no component installs anything itself")
	}
	count := func(tree fs.FS) int {
		n := 0
		_ = fs.WalkDir(tree, ".", func(_ string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return err
		})
		return n
	}
	wiring, err := WiringTree(nil)
	if err != nil {
		t.Fatal(err)
	}
	whole, err := Tree(nil)
	if err != nil {
		t.Fatal(err)
	}
	inits := 0
	for _, c := range initializing {
		inits += count(c.Init)
	}
	if count(wiring)+inits != count(whole) {
		t.Errorf("wiring (%d files) and inits (%d files) do not add up to the whole tree (%d files)", count(wiring), inits, count(whole))
	}
}
