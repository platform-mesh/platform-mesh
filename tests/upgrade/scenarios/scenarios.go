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

// Package scenarios holds what the upgrade test (tests/upgrade) expects to
// survive an upgrade of Platform Mesh. A scenario is something a user of the
// release has: it lists steps that seed it into the release, steps that
// validate that it is there and works, and steps that go on working with it
// after the upgrade. The upgrade test calls Seed and Validate on the release,
// and Validate again and then After on the checkout. The steps are run by
// tests/framework/steps: each is called until it returns nil.

package scenarios

import (
	"testing"

	"github.com/stretchr/testify/require"

	"go.platform-mesh.io/platform-mesh/tests/framework/pm"
	"go.platform-mesh.io/platform-mesh/tests/framework/steps"
)

// Environment is the installation the steps work on: a deployed Platform
// Mesh as the framework knows it. The upgrade test implements it for the
// kind cluster it installs Platform Mesh into.
type Environment = pm.Installation

// A Step is a step (tests/framework/steps) on an Environment: one thing a
// scenario does to the installation, or expects of it. It does one pass and
// is called again until it returns nil, so it does not wait and has to be
// idempotent.
//
// Requires are the features (pm.Feature) the step needs: on an installation
// without one of them the step is left out, and the scenario goes on
// without it. A step that only makes sense with an identity provider of
// its own, like giving a user of a Keycloak realm a password, says so here.
type Step struct {
	Name     string
	Run      stepFunc
	Requires []pm.Feature
}

// A Scenario is something a user of the release has, and expects to find and
// to work after the upgrade.
//
// ORDER MATTERS within a scenario: its steps run in the order they are
// listed, each only once the one before returned nil, so a step can rely on
// what the steps before it left behind. Say why at the place they are
// listed.
type Scenario struct {
	Name string
	// Requires are the features (pm.Feature) the scenario needs: on an
	// installation without one of them it is skipped as a whole.
	Requires []pm.Feature
	// Seed creates the data, on the release. A kept cluster is seeded
	// again by the next run.
	Seed []Step
	// Validate finds the data and checks that it works. It runs on the
	// release, right after Seed, and again after the upgrade, so it must
	// not change the installation, and it must not create what it looks
	// for: what is gone has to fail it.
	Validate []Step
	// After goes on working with the data, on the checkout, once Validate
	// held there: it changes it, adds to it, deletes it, as the user would
	// after the upgrade. This is where the new code has to cope with what
	// the old code wrote. It runs once. What it leaves behind, Seed has
	// to be able to bring back to what Validate expects, for the next
	// run on a kept cluster.
	After []Step
}

// The features steps and scenarios commonly require.
var (
	needsKeycloak   = []pm.Feature{pm.WithKeycloak}
	needsIAMService = []pm.Feature{pm.WithIAMService}
	needsOpenFGA    = []pm.Feature{pm.WithOpenFGA}
)

// All returns the scenarios the upgrade test runs.
//
// ORDER MATTERS little here: the scenarios run in this order, but one that
// fails does not stop the next, so a scenario must not rely on another one.
// What has to happen in sequence belongs into one scenario.
func All() []Scenario {
	return []Scenario{
		Tenant(),
		Roles(),
		Isolation(),
		Offboarding(),
		Provider(),
		Platform(),
		Extensions(),
	}
}

// Seed runs the seed steps of every scenario against env.
func Seed(t *testing.T, env Environment) {
	t.Helper()
	run(t, env, func(s Scenario) []Step { return s.Seed })
}

// Validate runs the validate steps of every scenario against env.
func Validate(t *testing.T, env Environment) {
	t.Helper()
	run(t, env, func(s Scenario) []Step { return s.Validate })
}

// After runs the after steps of every scenario against env.
func After(t *testing.T, env Environment) {
	t.Helper()
	run(t, env, func(s Scenario) []Step { return s.After })
}

// run runs every scenario as a subtest of its name. A scenario that fails
// does not stop the others. Scenarios and steps that need a feature the
// installation does not have are skipped.
func run(t *testing.T, env Environment, of func(Scenario) []Step) {
	t.Helper()
	features, err := pm.FeaturesOf(t.Context(), env)
	require.NoError(t, err, "detecting the features of the installation")
	t.Logf("features of the installation: %s", features)
	for _, s := range All() {
		t.Run(s.Name, func(t *testing.T) {
			if missing := features.Missing(s.Requires...); len(missing) != 0 {
				t.Skipf("needs %v", missing)
			}
			steps.Run(t, env, applicable(t, features, of(s))...)
		})
	}
}

// applicable returns the steps of list whose features the installation
// has, as steps of the framework, and logs the others.
func applicable(t *testing.T, features pm.Features, list []Step) []steps.Step[Environment] {
	t.Helper()
	out := make([]steps.Step[Environment], 0, len(list))
	for _, step := range list {
		if missing := features.Missing(step.Requires...); len(missing) != 0 {
			t.Logf("step %q: left out, needs %v", step.Name, missing)
			continue
		}
		out = append(out, steps.Step[Environment]{Name: step.Name, Run: step.Run})
	}
	return out
}
