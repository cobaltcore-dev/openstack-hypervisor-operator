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
	"errors"
	"flag"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/earthboundkid/flagx/v2"
	"github.com/urfave/sflags"
	"github.com/urfave/sflags/gen/gflag"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type sflagsTraits map[string]int

func (t *sflagsTraits) Set(value string) error {
	var next sflagsTraits
	if value != "" {
		if err := json.Unmarshal([]byte(value), &next); err != nil {
			return err
		}
	}
	*t = next
	return nil
}

func (t *sflagsTraits) String() string {
	if t == nil {
		return ""
	}
	b, _ := json.Marshal(*t)
	return string(b)
}

func (*sflagsTraits) Type() string { return "JSON" }

type sflagsOptions struct {
	CertificateInterfaceIncludeRegex string        `desc:"Interface include filter"`
	EvictionConcurrency              int           `desc:"Concurrent migrations"`
	EvictionTraitConcurrency         sflagsTraits  `desc:"JSON trait limits"`
	AgentNamespaces                  []string      `desc:"Agent namespaces"`
	OnboardingTimeout                time.Duration `desc:"Onboarding timeout"`
	FutureField                      int           `desc:"Untyped discovery test"`
}

func parseSflagsFlagx(args ...string) (sflagsOptions, ctrlzap.Options, bool, bool, string, error) {
	cfg := sflagsOptions{CertificateInterfaceIncludeRegex: "^vlan_[0-9]+$", EvictionConcurrency: 1, OnboardingTimeout: time.Hour}
	fs := flag.NewFlagSet("manager", flag.ContinueOnError)
	var output bytes.Buffer
	fs.SetOutput(&output)
	leader := fs.Bool("leader-elect", false, "Enable leader election")
	version := fs.Bool("version", false, "Print version")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)
	options, err := sflags.ParseStruct(&cfg)
	if err != nil {
		return cfg, zap, *leader, *version, output.String(), err
	}
	for _, option := range options {
		option.Usage += fmt.Sprintf(" (env %s)", strings.Join(option.EnvNames, ", "))
	}
	gflag.GenerateTo(options, fs)
	if err = fs.Parse(args); err != nil || *version {
		return cfg, zap, *leader, *version, output.String(), err
	}
	seen := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	env := flag.NewFlagSet("environment", flag.ContinueOnError)
	env.SetOutput(io.Discard)
	env.Usage = func() {}
	for _, option := range options {
		if !seen[option.Name] && len(option.EnvNames) > 0 {
			env.Var(option.Value, option.Name, option.Usage)
		}
	}
	err = flagx.ParseEnv(env, "")
	return cfg, zap, *leader, *version, output.String(), err
}

func TestSflagsFlagxPrecedenceAndLogging(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"OLD":1}`)
	t.Setenv("AGENT_NAMESPACES", "one,two")
	t.Setenv("FUTURE_FIELD", "7")
	t.Setenv("METRICS_SECURE", "invalid")
	cfg, zap, leader, _, _, err := parseSflagsFlagx("--eviction-concurrency=4", `--eviction-trait-concurrency={"NEW":3}`, "-leader-elect", "-zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.CertificateInterfaceIncludeRegex != "" || cfg.EvictionConcurrency != 4 ||
		cfg.FutureField != 7 || cfg.OnboardingTimeout != time.Hour || zap.Development || !leader ||
		!reflect.DeepEqual(cfg.EvictionTraitConcurrency, sflagsTraits{"NEW": 3}) ||
		!reflect.DeepEqual(cfg.AgentNamespaces, []string{"one", "two"}) {
		t.Fatalf("cfg=%+v zap=%+v leader=%v err=%v", cfg, zap, leader, err)
	}
}

func TestSflagsFlagxEmptyMapsAndCLI(t *testing.T) {
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
	cfg, _, _, _, _, err := parseSflagsFlagx()
	if err != nil || len(cfg.EvictionTraitConcurrency) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "env")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"OLD":1}`)
	cfg, _, _, _, _, err = parseSflagsFlagx("--certificate-interface-include-regex=", "--eviction-trait-concurrency=")
	if err != nil || cfg.CertificateInterfaceIncludeRegex != "" || len(cfg.EvictionTraitConcurrency) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestSflagsFlagxHelpVersionInvalid(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, _, _, help, err := parseSflagsFlagx("--help")
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help err=%v", err)
	}
	for _, want := range []string{"CERTIFICATE_INTERFACE_INCLUDE_REGEX", "EVICTION_CONCURRENCY", "zap-devel"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q: %s", want, help)
		}
	}
	_, _, _, version, _, err := parseSflagsFlagx("--version")
	if err != nil || !version {
		t.Fatalf("version=%v err=%v", version, err)
	}
	_, _, _, _, _, err = parseSflagsFlagx()
	if err == nil {
		t.Fatal("invalid environment should fail when no override is provided")
	}
}

func TestSflagsSilentlySkipsNamedPrimitive(t *testing.T) {
	type count int
	cfg := struct{ Future count }{}
	options, err := sflags.ParseStruct(&cfg)
	if err != nil || len(options) != 0 {
		t.Fatalf("options=%+v err=%v", options, err)
	}
	t.Log("unsupported named primitive is silently skipped")
}
