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
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	flags "github.com/jessevdk/go-flags"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type jsonTraits map[string]int

func (t *jsonTraits) UnmarshalFlag(value string) error {
	var traits jsonTraits
	if value != "" {
		if err := json.Unmarshal([]byte(value), &traits); err != nil {
			return err
		}
	}
	*t = traits
	return nil
}

type goFlagsJSONConfig struct {
	Include     string     `long:"certificate-interface-include-regex" default:"^vlan_[0-9]+$" description:"Include filter"`
	Concurrency int        `long:"eviction-concurrency" default:"1" description:"Migration limit"`
	Traits      jsonTraits `long:"eviction-trait-concurrency" description:"JSON trait limits"`
	Namespaces  []string   `long:"agent-namespaces" env-delim:"," description:"Agent namespaces"`
}

func parseGoFlagsJSON(args ...string) (goFlagsJSONConfig, ctrlzap.Options, bool, *flags.Parser, error) {
	var cfg goFlagsJSONConfig
	fs := flag.NewFlagSet("external", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	leader := fs.Bool("leader-elect", false, "Leader election")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)
	p := flags.NewParser(&cfg, flags.HelpFlag|flags.AllowBoolValues)
	for _, option := range p.Command.Groups()[0].Options() {
		option.EnvDefaultKey = strings.ToUpper(strings.ReplaceAll(option.LongName, "-", "_"))
	}
	fs.VisitAll(func(f *flag.Flag) {
		option := &flags.Option{LongName: f.Name, Description: f.Usage, Default: []string{f.DefValue}}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			option.OptionalArgument = true
			option.OptionalValue = []string{"true"}
		}
		p.AddOption(option, func(value string) error {
			if option.IsSetDefault() {
				return nil
			}
			return f.Value.Set(value)
		})
	})
	_, err := p.ParseArgs(args)
	return cfg, zap, *leader, p, err
}

func TestGoFlagsJSONEnvAndOverride(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"OLD":1,"OTHER":2}`)
	t.Setenv("AGENT_NAMESPACES", "first,second")
	cfg, zap, leader, _, err := parseGoFlagsJSON("--eviction-concurrency=4", `--eviction-trait-concurrency={"NEW":3}`, "--leader-elect", "--zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.Include != "" || cfg.Concurrency != 4 || zap.Development || !leader ||
		!reflect.DeepEqual(cfg.Traits, jsonTraits{"NEW": 3}) || !reflect.DeepEqual(cfg.Namespaces, []string{"first", "second"}) {
		t.Fatalf("cfg=%+v zap=%+v leader=%v err=%v", cfg, zap, leader, err)
	}
}

func TestGoFlagsJSONEmptyValues(t *testing.T) {
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
	cfg, _, _, _, err := parseGoFlagsJSON()
	if err != nil || len(cfg.Traits) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"OLD":1}`)
	cfg, _, _, _, err = parseGoFlagsJSON("--eviction-trait-concurrency=")
	if err != nil || len(cfg.Traits) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	cfg, _, _, _, err = parseGoFlagsJSON(`--eviction-trait-concurrency={"FIRST":1}`, `--eviction-trait-concurrency={"FINAL":2}`)
	if err != nil || !reflect.DeepEqual(cfg.Traits, jsonTraits{"FINAL": 2}) {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestGoFlagsJSONInvalidValuesAndHelp(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, _, p, err := parseGoFlagsJSON("--help")
	if !flags.WroteHelp(err) {
		t.Fatalf("expected help, got %v", err)
	}
	var help bytes.Buffer
	p.WriteHelp(&help)
	for _, s := range []string{"EVICTION_CONCURRENCY", "zap-devel"} {
		if !strings.Contains(help.String(), s) {
			t.Errorf("help missing %s: %s", s, help.String())
		}
	}
	_, _, _, _, err = parseGoFlagsJSON("--eviction-concurrency=3", "--eviction-trait-concurrency=not-json")
	if err == nil {
		t.Fatal("invalid JSON accepted")
	}
	_, _, _, _, err = parseGoFlagsJSON("--eviction-concurrency=3", "--zap-encoder=invalid")
	if err == nil {
		t.Fatal("invalid logging flag accepted")
	}
	_, _, _, _, err = parseGoFlagsJSON("--eviction-concurrency=3", "-leader-elect")
	if err == nil {
		t.Fatal("expected single-dash long flag to be rejected")
	}
	t.Logf("single-dash flag remains unsupported: %v", err)
}

func TestGoFlagsJSONVersionCallback(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	var cfg goFlagsJSONConfig
	p := flags.NewParser(&cfg, flags.HelpFlag|flags.AllowBoolValues)
	for _, option := range p.Command.Groups()[0].Options() {
		option.EnvDefaultKey = strings.ToUpper(strings.ReplaceAll(option.LongName, "-", "_"))
	}
	done := fmt.Errorf("version requested")
	p.AddOption(&flags.Option{LongName: "version", OptionalArgument: true, OptionalValue: []string{"true"}, Default: []string{"false"}}, func(value string) error {
		if value == "true" {
			return done
		}
		return nil
	})
	_, err := p.ParseArgs([]string{"--version"})
	if err == nil || !strings.Contains(err.Error(), done.Error()) {
		t.Fatalf("version did not run before env parsing: %v", err)
	}
}
