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

// Package e2e decides which e2e tests run against the installation at hand,
// the way kcp's test/e2e/framework does: a test names its suite first, and
// then asks for what it needs from the installation. A test whose suite is
// not selected, or whose needs the installation does not meet, is skipped.
package e2e

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	// Parallel is the suite of the tests that share an installation with
	// each other: each brings its own organization, workspaces and users
	// and leaves the others alone. It is selected by default.
	Parallel = "parallel"
	// Serial is the suite of the tests that disrupt the installation, for
	// example by stopping kcp or restoring etcd. They run alone, one at a
	// time, and only when selected.
	Serial = "serial"
)

// SuitesEnv selects the suites that run, comma-separated. Unset, only
// Parallel runs.
const SuitesEnv = "E2E_SUITES"

// Suite skips the test unless its suite is selected in E2E_SUITES. Call it
// first in every e2e test.
func Suite(t testing.TB, suite string) {
	t.Helper()
	if !selected(os.Getenv(SuitesEnv), suite) {
		t.Skipf("suite %s is not selected; set %s=%s to run it", suite, SuitesEnv, suite)
	}
}

func selected(suites, suite string) bool {
	if strings.TrimSpace(suites) == "" {
		suites = Parallel
	}
	names := strings.Split(suites, ",")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	return slices.Contains(names, suite)
}
