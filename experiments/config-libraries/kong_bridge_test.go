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
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func bindKong(cfg any, fs *flag.FlagSet) (func() error, error) {
	p, err := kong.New(cfg,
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
	for _, f := range p.Model.Flags {
		f.Value.Tag.Envs = nil
		if f.Name == "help" {
			continue
		}
		usage := f.Help
		if f.HasDefault {
			usage += fmt.Sprintf(" (default %s)", f.Default)
		}
		if len(f.Envs) > 0 {
			usage += " [env: " + strings.Join(f.Envs, ", ") + "]"
		}
		set := func(value string) error {
			args = append(args, "--"+f.Name+"="+value)
			return nil
		}
		if f.IsBool() {
			fs.BoolFunc(f.Name, usage, set)
		} else {
			fs.Func(f.Name, usage, set)
		}
	}
	return func() error {
		_, err := p.Parse(args)
		return err
	}, nil
}

func TestKongStandardFlagBridge(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
		t.Setenv("EVICTION_TRAIT_CONCURRENCY", "A=1,B=2")
		t.Setenv("AGENT_NAMESPACES", "first,second")
		t.Setenv("FUTURE_FIELD", "17")
		cfg, _, _, err := parseKongBridge(t, nil)
		if err != nil || cfg.CertificateInterfaceIncludeRegex != "" ||
			!reflect.DeepEqual(cfg.EvictionTraitConcurrency, map[string]int{"A": 1, "B": 2}) ||
			!reflect.DeepEqual(cfg.AgentNamespaces, []string{"first", "second"}) || cfg.FutureField != 17 ||
			cfg.EvictionConcurrency != 1 || !cfg.MetricsSecure {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
	})
	t.Run("CLI overrides invalid env and replaces map", func(t *testing.T) {
		t.Setenv("EVICTION_CONCURRENCY", "bad")
		t.Setenv("EVICTION_TRAIT_CONCURRENCY", "OLD=0,OTHER=2")
		cfg, z, _, err := parseKongBridge(t, []string{"-leader-elect", "--eviction-concurrency=4", "--eviction-trait-concurrency=NEW=3", "--metrics-secure=false", "--zap-devel=false", "--zap-encoder=json", "--zap-log-level=debug"})
		if err != nil || cfg.EvictionConcurrency != 4 || !cfg.LeaderElect || cfg.MetricsSecure || z.Development ||
			!reflect.DeepEqual(cfg.EvictionTraitConcurrency, map[string]int{"NEW": 3}) {
			t.Fatalf("cfg=%+v zap-devel=%v err=%v", cfg, z.Development, err)
		}
	})
	t.Run("invalid env rejected without override", func(t *testing.T) {
		t.Setenv("EVICTION_CONCURRENCY", "bad")
		_, _, _, err := parseKongBridge(t, nil)
		if err == nil {
			t.Fatal("invalid env was accepted")
		}
	})
	t.Run("empty map env", func(t *testing.T) {
		t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
		cfg, _, _, err := parseKongBridge(t, nil)
		if err != nil || len(cfg.EvictionTraitConcurrency) != 0 {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
	})
	t.Run("empty map flag clears env", func(t *testing.T) {
		t.Setenv("EVICTION_TRAIT_CONCURRENCY", "A=1")
		cfg, _, _, err := parseKongBridge(t, []string{"--eviction-trait-concurrency="})
		if err != nil || len(cfg.EvictionTraitConcurrency) != 0 {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
	})
	t.Run("empty string flag clears env", func(t *testing.T) {
		t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "custom")
		cfg, _, _, err := parseKongBridge(t, []string{"--certificate-interface-include-regex="})
		if err != nil || cfg.CertificateInterfaceIncludeRegex != "" {
			t.Fatalf("cfg=%+v err=%v", cfg, err)
		}
	})
	t.Run("help before invalid env", func(t *testing.T) {
		t.Setenv("EVICTION_CONCURRENCY", "bad")
		_, _, help, err := parseKongBridge(t, []string{"--help"})
		if !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("expected help, got %v", err)
		}
		for _, s := range []string{"EVICTION_CONCURRENCY", "CERTIFICATE_INTERFACE_INCLUDE_REGEX", "zap-devel", "default 1"} {
			if !strings.Contains(help, s) {
				t.Errorf("help missing %q: %s", s, help)
			}
		}
	})
	t.Run("unsupported field", func(t *testing.T) {
		_, err := bindKong(&struct{ Ch chan int }{}, flag.NewFlagSet("test", flag.ContinueOnError))
		if err == nil {
			t.Fatal("unsupported field was silently ignored")
		}
	})
}

func TestKongTraitLeadingZeroObserved(t *testing.T) {
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	cfg, _, _, err := parseKongBridge(t, []string{"--eviction-trait-concurrency=CUSTOM_A=010"})
	old, oldErr := strconv.Atoi("010")
	if err != nil || oldErr != nil || cfg.EvictionTraitConcurrency["CUSTOM_A"] != 8 || old != 10 {
		t.Fatalf("Kong=%v old=%d err=%v oldErr=%v", cfg.EvictionTraitConcurrency, old, err, oldErr)
	}
	t.Log("Kong parses 010 as octal 8; the previous strconv.Atoi parser treats it as decimal 10")
}

func parseKongBridge(t *testing.T, args []string) (kongOptions, ctrlzap.Options, string, error) {
	t.Helper()
	var cfg kongOptions
	var out bytes.Buffer
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(&out)
	z := ctrlzap.Options{Development: true}
	z.BindFlags(fs)
	parse, err := bindKong(&cfg, fs)
	if err == nil {
		err = fs.Parse(args)
	}
	if err == nil {
		err = parse()
	}
	return cfg, z, out.String(), err
}
