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
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pmkeycloakoperator "go.platform-mesh.io/apis/static-assets/components/pm-keycloak-operator"
	pmopenfgaoperator "go.platform-mesh.io/apis/static-assets/components/pm-openfga-operator"
	terminalcontrollermanager "go.platform-mesh.io/apis/static-assets/components/terminal-controller-manager"
	pmbootstrap "go.platform-mesh.io/golang-commons/bootstrap"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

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

func goldenData(c combo) map[string]any {
	return map[string]any{
		"baseDomainPort":                                            "portal.example.com:8443",
		"apiExportRootTenancyKcpIoIdentityHash":                     "tenancyhash",
		"apiExportRootShardsKcpIoIdentityHash":                      "shardshash",
		"apiExportRootTopologyKcpIoIdentityHash":                    "topologyhash",
		"registrationAllowed":                                       true,
		"welcomeAdditionalRedirectUris":                             []string{"https://extra.example.com/callback"},
		"welcomeAdditionalPostLogoutRedirectUris":                   []string{"https://extra.example.com/logout"},
		"welcomeAudiences":                                          []string{"welcome", "kubectl"},
		"userClaim":                                                 "email",
		"domainCA":                                                  "ZG9tYWluLWNh",
		"domainCADec":                                               "domain-ca",
		"featureDisableEmailVerification":                           false,
		"featureDisableContentConfigurations":                       false,
		"featureDisableIDPWebhook":                                  !c.keycloak,
		"account-operator.webhooks.core.platform-mesh.io.ca-bundle": "YWNjb3VudA==",
		"organization-validator.webhooks.core.platform-mesh.io.ca-bundle":                  "b3Jn",
		"identityproviderconfiguration-validator.webhooks.core.platform-mesh.io.ca-bundle": "aWRw",
	}
}

func goldenTree(t *testing.T, c combo) fs.FS {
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

// TestTreeGolden pins down, for every combination of the optional
// components, which objects are applied to which workspace and in which
// order. Run with -update after an intended change of the manifests.
func TestTreeGolden(t *testing.T) {
	for _, keycloak := range []bool{true, false} {
		for _, openfga := range []bool{true, false} {
			for _, terminal := range []bool{true, false} {
				c := combo{keycloak, openfga, terminal}
				t.Run(c.String(), func(t *testing.T) {
					var lines []string
					err := pmbootstrap.Walk(goldenTree(t, c), ".", pmbootstrap.RootWorkspace, goldenData(c), func(wsPath, file string, obj *unstructured.Unstructured) error {
						raw, err := json.Marshal(obj.Object)
						if err != nil {
							return err
						}
						lines = append(lines, fmt.Sprintf("%s %s %s %s %x", wsPath, file, obj.GetKind(), obj.GetName(), sha256.Sum256(raw)))
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
					got := strings.Join(lines, "\n") + "\n"
					golden := filepath.Join("testdata", "tree-"+c.String()+".golden")
					if *update {
						if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
							t.Fatal(err)
						}
						return
					}
					want, err := os.ReadFile(golden)
					if err != nil {
						t.Fatal(err)
					}
					if got != string(want) {
						t.Errorf("the tree differs from %s (run with -update if intended)\n%s", golden, diffLines(string(want), got))
					}
				})
			}
		}
	}
}

func diffLines(want, got string) string {
	have := map[string]bool{}
	for _, l := range strings.Split(got, "\n") {
		have[l] = true
	}
	wanted := map[string]bool{}
	var out []string
	for _, l := range strings.Split(want, "\n") {
		wanted[l] = true
		if !have[l] {
			out = append(out, "- "+l)
		}
	}
	for _, l := range strings.Split(got, "\n") {
		if !wanted[l] {
			out = append(out, "+ "+l)
		}
	}
	if len(out) == 0 {
		return "(same objects, different order)"
	}
	return strings.Join(out, "\n")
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
