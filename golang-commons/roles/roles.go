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

	"github.com/spf13/pflag"
)

// FlagName is the name of the flag that selects the roles of a process.
const FlagName = "roles"

// Names returns the names of roles.
func Names[R ~string](roles []R) []string {
	names := make([]string, 0, len(roles))
	for _, role := range roles {
		names = append(names, string(role))
	}
	return names
}

// Parse turns role names into roles, in the order given and without
// repetitions. It fails on a name that is not in known and on an empty list.
func Parse[R ~string](names []string, known []R) ([]R, error) {
	isKnown := map[R]bool{}
	for _, role := range known {
		isKnown[role] = true
	}
	seen := map[R]bool{}
	var roles []R
	for _, name := range names {
		role := R(name)
		if !isKnown[role] {
			return nil, fmt.Errorf("unknown role %q, the roles are %q", name, Names(known))
		}
		if seen[role] {
			continue
		}
		seen[role] = true
		roles = append(roles, role)
	}
	if len(roles) == 0 {
		return nil, errors.New("at least one role must be set")
	}
	return roles, nil
}

// AddFlag adds the --roles flag to fs. names holds its value and its
// default: every role of the component.
func AddFlag(fs *pflag.FlagSet, names *[]string) {
	fs.StringSliceVar(names, FlagName, *names,
		"Roles to run in this process, comma-separated. The default runs all of them; name a subset to spread the roles over several Deployments")
}

// AddMissingFlags adds the flags that register defines to fs, leaving out
// the ones fs has under the same name already. It is for a command that runs
// several roles whose flag sets overlap: the caller copies the value of an
// overlapping flag to the role whose flag was left out.
func AddMissingFlags(fs *pflag.FlagSet, register func(*pflag.FlagSet)) {
	scratch := pflag.NewFlagSet("", pflag.ContinueOnError)
	register(scratch)
	scratch.VisitAll(func(f *pflag.Flag) {
		if fs.Lookup(f.Name) == nil {
			fs.AddFlag(f)
		}
	})
}
