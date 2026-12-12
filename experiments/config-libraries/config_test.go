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
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	flags "github.com/jessevdk/go-flags"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type certificate struct {
	Include string `long:"certificate-interface-include-regex" default:"^vlan_[0-9]+$" description:"Filter interfaces"`
}

type eviction struct {
	Concurrency int            `long:"eviction-concurrency" default:"1" description:"Limit concurrent migrations"`
	Traits      map[string]int `long:"eviction-trait-concurrency" env-delim:"," description:"Trait limits"`
}

type configuration struct {
	Certificate certificate
	Eviction    eviction
	Namespaces  []string      `long:"agent-namespaces" env-delim:"," description:"Agent namespaces"`
	Timeout     time.Duration `long:"onboarding-timeout" default:"1h" description:"Onboarding timeout"`
}

func parse(args ...string) (configuration, bool, ctrlzap.Options, *flags.Parser, error) {
	var cfg configuration
	fs := flag.NewFlagSet("external", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	secureMetrics := true
	fs.BoolVar(&secureMetrics, "metrics-secure", true, "Secure metrics")
	fs.Bool("version", false, "Print version")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)

	p := flags.NewParser(&cfg, flags.HelpFlag|flags.AllowBoolValues|flags.PassDoubleDash)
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
	return cfg, secureMetrics, zap, p, err
}

func TestDefaultsAndEmptyRegexEnv(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	cfg, secure, _, _, err := parse()
	if err != nil || cfg.Certificate.Include != "" || cfg.Eviction.Concurrency != 1 || cfg.Timeout != time.Hour || !secure {
		t.Fatalf("cfg=%+v, secure=%v, err=%v", cfg, secure, err)
	}
}

func TestEnvAndFlagMapPrecedence(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "not-an-int")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "OLD:0,OTHER:2")
	cfg, _, _, _, err := parse("--eviction-concurrency=4", "--eviction-trait-concurrency=NEW:3")
	if err != nil || cfg.Eviction.Concurrency != 4 || !reflect.DeepEqual(cfg.Eviction.Traits, map[string]int{"NEW": 3}) {
		t.Fatalf("cfg=%+v, err=%v", cfg, err)
	}
}

func TestEnvMapAndNamespaces(t *testing.T) {
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "A:1,B:2")
	t.Setenv("AGENT_NAMESPACES", "first,second")
	cfg, _, _, _, err := parse()
	if err != nil || !reflect.DeepEqual(cfg.Eviction.Traits, map[string]int{"A": 1, "B": 2}) || !reflect.DeepEqual(cfg.Namespaces, []string{"first", "second"}) {
		t.Fatalf("cfg=%+v, err=%v", cfg, err)
	}
}

func TestLoggingAndImportedBooleanFlags(t *testing.T) {
	_, secure, z, _, err := parse("--metrics-secure=false", "--zap-devel=false", "--zap-encoder=json", "--zap-log-level=debug", "--zap-stacktrace-level=error", "--zap-time-encoding=iso8601")
	if err != nil || secure || z.Development {
		t.Fatalf("secure=%v, zap development=%v, err=%v", secure, z.Development, err)
	}
	_, secure, z, _, err = parse("--metrics-secure", "--zap-devel")
	if err != nil || !secure || !z.Development {
		t.Fatalf("secure=%v, zap development=%v, err=%v", secure, z.Development, err)
	}
	_, _, _, _, err = parse("--zap-encoder=invalid")
	if err == nil {
		t.Fatal("expected invalid encoder error")
	}
}

func TestHelpAndInvalidEnvironment(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "bad")
	_, _, _, parser, err := parse("--help")
	if fe, ok := err.(*flags.Error); !ok || fe.Type != flags.ErrHelp {
		t.Fatalf("expected help, got %v", err)
	}
	var buf bytes.Buffer
	parser.WriteHelp(&buf)
	for _, s := range []string{"EVICTION_CONCURRENCY", "CERTIFICATE_INTERFACE_INCLUDE_RE", "zap-devel"} {
		if !strings.Contains(buf.String(), s) {
			t.Errorf("help missing %s: %s", s, buf.String())
		}
	}
}

func TestVersionAndInvalidEnvironmentObserved(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "bad")
	_, _, _, _, err := parse("--version")
	if err == nil {
		t.Fatal("expected invalid environment error")
	}
	t.Logf("version flag still parses invalid environment: %v", err)
}

func TestEmptyMapEnvironmentObserved(t *testing.T) {
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
	_, _, _, _, err := parse()
	if err == nil {
		t.Fatal("expected an error for empty map")
	}
	t.Logf("empty trait map is rejected: %v", err)
}

func TestUntaggedFieldObserved(t *testing.T) {
	t.Setenv("NEW_FIELD", "7")
	cfg := struct {
		NewField int
	}{}
	p := flags.NewParser(&cfg, flags.None)
	if _, err := p.ParseArgs(nil); err != nil {
		t.Fatal(err)
	}
	if cfg.NewField != 0 || p.FindOptionByLongName("new-field") != nil {
		t.Fatalf("untagged field unexpectedly bound: %+v", cfg)
	}
	t.Log("untagged fields are silently skipped")
}
