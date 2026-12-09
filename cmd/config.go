/*
SPDX-FileCopyrightText: Copyright 2026 SAP SE or an SAP affiliate company and cobaltcore-dev contributors
SPDX-License-Identifier: Apache-2.0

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

package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/alecthomas/kong"
)

func bindOptions(fs *flag.FlagSet, cfg any) (func() error, error) {
	parser, err := kong.New(cfg,
		kong.DefaultEnvars(""),
		kong.Resolvers(kong.ResolverFunc(func(_ *kong.Context, _ *kong.Path, f *kong.Flag) (any, error) {
			for _, name := range f.Envs {
				if value, ok := os.LookupEnv(name); ok {
					return value, nil
				}
			}
			return nil, nil
		})),
	)
	if err != nil {
		return nil, err
	}

	var args []string
	positions := map[string]int{}
	for _, f := range parser.Model.Flags {
		// Kong normally parses env defaults before CLI flags; resolve them after
		// flags so an invalid environment cannot block a valid CLI override.
		f.Value.Tag.Envs = nil
		if f.Name == "help" {
			continue
		}
		if fs.Lookup(f.Name) != nil {
			return nil, fmt.Errorf("duplicate flag --%s", f.Name)
		}
		usage := f.Help
		if f.HasDefault {
			usage += fmt.Sprintf(" (default %s)", f.Default)
		}
		if len(f.Envs) != 0 {
			usage += " [env: " + strings.Join(f.Envs, ", ") + "]"
		}
		set := func(value string) error {
			arg := "--" + f.Name + "=" + value
			// The existing collection flags use the last occurrence.
			if f.IsCumulative() {
				if pos, ok := positions[f.Name]; ok {
					args[pos] = arg
					return nil
				}
				positions[f.Name] = len(args)
			}
			args = append(args, arg)
			return nil
		}
		if f.IsBool() {
			fs.BoolFunc(f.Name, usage, set)
		} else {
			fs.Func(f.Name, usage, set)
		}
	}
	return func() error {
		_, err := parser.Parse(args)
		return err
	}, nil
}
