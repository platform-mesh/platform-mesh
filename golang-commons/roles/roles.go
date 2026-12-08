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

// Package roles is the --roles flag of the components that are made of
// several roles (a controller, an initializer, a terminator, a server ...).
// Such a component runs all of its roles in one process by default and a
// subset of them when the roles are spread over several Deployments.
package roles

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/pflag"
)

// Flag is the value of a --roles flag: the roles to run in the process, a
// subset of the roles of the component. It is every role until the flag is
// set. Register it with pflag's Var, or with AddFlag for the usual name and
// usage.
type Flag[R ~string] struct {
	// Roles are the selected roles, in the order given and without
	// repetitions.
	Roles []R

	known []R
	set   bool
}

var _ pflag.Value = &Flag[string]{}

// NewFlag returns a flag that selects among known and defaults to all of them.
func NewFlag[R ~string](known ...R) *Flag[R] {
	return &Flag[R]{Roles: slices.Clone(known), known: slices.Clone(known)}
}

// AddFlag adds the flag to fs as --roles.
func (f *Flag[R]) AddFlag(fs *pflag.FlagSet) {
	fs.Var(f, "roles", "Roles to run in this process, comma-separated. The default runs all of them; name a subset to spread the roles over several Deployments")
}

// Set selects the comma-separated roles of value. The first Set replaces the
// default, a repeated flag adds to the selection. It fails on a name that is
// not a role of the component and on an empty value.
func (f *Flag[R]) Set(value string) error {
	var roles []R
	if f.set {
		roles = slices.Clone(f.Roles)
	}
	for _, name := range strings.Split(value, ",") {
		role := R(strings.TrimSpace(name))
		if role == "" {
			continue
		}
		if !slices.Contains(f.known, role) {
			return fmt.Errorf("unknown role %q, the roles are %s", role, join(f.known))
		}
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		return errors.New("at least one role must be set")
	}
	f.Roles = roles
	f.set = true
	return nil
}

// String returns the selected roles, comma-separated.
func (f *Flag[R]) String() string {
	return join(f.Roles)
}

// Type is the type of the value in the usage of the flag.
func (f *Flag[R]) Type() string {
	return "strings"
}

func join[R ~string](roles []R) string {
	names := make([]string, 0, len(roles))
	for _, role := range roles {
		names = append(names, string(role))
	}
	return strings.Join(names, ",")
}
