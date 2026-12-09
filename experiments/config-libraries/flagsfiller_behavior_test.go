// SPDX-FileCopyrightText: Copyright 2026 SAP SE or an SAP affiliate company and cobaltcore-dev contributors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//
// SPDX-License-Identifier: Apache-2.0

package evaluation

import (
	"flag"
	"io"
	"testing"

	"github.com/earthboundkid/flagx/v2"
	"github.com/itzg/go-flagsfiller"
)

func parseFillerFlagx(t *testing.T, cfg any, args ...string) *flag.FlagSet {
	t.Helper()
	controller := flag.NewFlagSet("controller", flag.ContinueOnError)
	if err := flagsfiller.New(flagsfiller.WithEnv(""), flagsfiller.NoSetFromEnv()).Fill(controller, cfg); err != nil {
		t.Fatal(err)
	}
	cli := flag.NewFlagSet("cli", flag.ContinueOnError)
	controller.VisitAll(func(f *flag.Flag) { cli.Var(f.Value, f.Name, f.Usage) })
	if err := cli.Parse(args); err != nil {
		t.Fatal(err)
	}
	env := flag.NewFlagSet("environment", flag.ContinueOnError)
	env.SetOutput(io.Discard)
	env.Usage = func() {}
	for f, seen := range flagx.All(cli) {
		if !seen && controller.Lookup(f.Name) != nil {
			env.Var(f.Value, f.Name, f.Usage)
		}
	}
	if err := flagx.ParseEnv(env, ""); err != nil {
		t.Fatal(err)
	}
	return cli
}

func TestFillerFlagxAliasCanLosePrecedence(t *testing.T) {
	t.Setenv("LIMIT", "9")
	cfg := struct {
		Limit int `aliases:"l"`
	}{}
	parseFillerFlagx(t, &cfg, "-l=4")
	if cfg.Limit != 9 {
		t.Fatalf("expected the environment to overwrite the CLI alias, got %d", cfg.Limit)
	}
	t.Log("an environment value overrides an explicitly set CLI alias")
}

func TestFillerFlagxCustomEnvNameIgnored(t *testing.T) {
	t.Setenv("CUSTOM_LIMIT", "7")
	t.Setenv("LIMIT", "9")
	cfg := struct {
		Limit int `env:"CUSTOM_LIMIT"`
	}{}
	parseFillerFlagx(t, &cfg)
	if cfg.Limit != 9 {
		t.Fatalf("expected derived LIMIT to be used instead of CUSTOM_LIMIT, got %d", cfg.Limit)
	}
	t.Log("a custom env tag is ignored by flagx")
}

func TestFillerSilentlySkipsIntMap(t *testing.T) {
	var cfg struct{ Limits map[string]int }
	fs := flag.NewFlagSet("controller", flag.ContinueOnError)
	err := flagsfiller.New().Fill(fs, &cfg)
	if err != nil || fs.Lookup("limits") != nil {
		t.Fatalf("unsupported map should be skipped without an error: flag=%v err=%v", fs.Lookup("limits"), err)
	}
	t.Log("map[string]int is silently skipped")
}
