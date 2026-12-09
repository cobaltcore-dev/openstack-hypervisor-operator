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
	"bytes"
	"errors"
	"flag"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/eviction"
	"github.com/urfave/sflags"
	"github.com/urfave/sflags/gen/gflag"
	"go.uber.org/zap/zapcore"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LABEL_SELECTOR", "AGENT_NAMESPACES", "CERTIFICATE_NAMESPACE", "CERTIFICATE_ISSUER_NAME",
		"CERTIFICATE_INTERFACE_INCLUDE_REGEX", "CERTIFICATE_INTERFACE_EXCLUDE_REGEX",
		"EVICTION_CONCURRENCY", "EVICTION_TRAIT_CONCURRENCY", "ONBOARDING_TIMEOUT",
		"LEADER_ELECT", "METRICS_SECURE", "FUTURE_FIELD",
	} {
		value, present := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(name, value)
			} else {
				_ = os.Unsetenv(name)
			}
		})
	}
}

func parseConfig(t *testing.T, args ...string) (options, ctrlzap.Options, string, error) {
	t.Helper()
	cfg := newOptions()
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var help bytes.Buffer
	fs.SetOutput(&help)
	fs.BoolVar(&cfg.LeaderElect, "leader-elect", false, "Enable leader election")
	fs.BoolVar(&cfg.MetricsSecure, "metrics-secure", true, "Serve metrics securely")
	fs.BoolVar(&cfg.Version, "version", false, "Print the version")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)
	fields, err := newParser(&cfg, fs)
	if err == nil {
		err = fs.Parse(args)
		if err == nil && !cfg.Version {
			err = parseEnv(fs, fields)
		}
	}
	if err == nil && !cfg.Version {
		for _, validate := range []func() error{cfg.Shared.Validate, cfg.Eviction.Validate, cfg.Certificate.Validate, cfg.NodeLifecycleOptions.Validate} {
			if err = validate(); err != nil {
				break
			}
		}
	}
	return cfg, zap, help.String(), err
}

func TestConfigurationDefaultsAndEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	cfg, _, _, err := parseConfig(t)
	if err != nil || cfg.Certificate.Namespace != "monsoon3" || cfg.Certificate.InterfaceIncludeRegex != `^vlan_[0-9]+$` ||
		cfg.Eviction.Concurrency != 1 || len(cfg.Eviction.TraitConcurrency) != 0 || cfg.NodeLifecycleOptions.OnboardingTimeout != time.Hour || !cfg.MetricsSecure {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	for name, value := range map[string]string{
		"LABEL_SELECTOR": "environment=true", "AGENT_NAMESPACES": "alpha,beta,alpha, ,gamma",
		"CERTIFICATE_NAMESPACE": "tenant", "CERTIFICATE_ISSUER_NAME": "issuer",
		"CERTIFICATE_INTERFACE_INCLUDE_REGEX": "", "CERTIFICATE_INTERFACE_EXCLUDE_REGEX": "lo",
		"EVICTION_CONCURRENCY": "4", "EVICTION_TRAIT_CONCURRENCY": `{"CUSTOM_A":1,"CUSTOM_B":2}`,
		"ONBOARDING_TIMEOUT": "75m",
	} {
		t.Setenv(name, value)
	}
	cfg, _, _, err = parseConfig(t)
	if err != nil || cfg.Shared.LabelSelector != "environment=true" || !reflect.DeepEqual(cfg.Shared.AgentNamespaces, []string{"alpha", "beta", "gamma"}) ||
		cfg.Certificate.Namespace != "tenant" || cfg.Certificate.IssuerName != "issuer" || cfg.Certificate.InterfaceIncludeRegex != "" ||
		cfg.Certificate.InterfaceExcludeRegex != "lo" || cfg.Eviction.Concurrency != 4 ||
		!reflect.DeepEqual(cfg.Eviction.TraitConcurrency, eviction.TraitLimits{"CUSTOM_A": 1, "CUSTOM_B": 2}) || cfg.NodeLifecycleOptions.OnboardingTimeout != 75*time.Minute {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigurationCLIOverride(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_NAMESPACES", "from-env")
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "invalid")
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "nonempty")
	cfg, zap, _, err := parseConfig(t, "--leader-elect", "--metrics-secure=false", "--eviction-concurrency=4",
		`--eviction-trait-concurrency={"CUSTOM_NEW":2,"CUSTOM_OTHER":3}`, "--agent-namespaces=from-cli,other",
		"--certificate-interface-include-regex=", "--zap-devel=false", "--zap-encoder=json", "--zap-log-level=debug")
	if err != nil || !cfg.LeaderElect || cfg.MetricsSecure || zap.Development || zap.Level == nil || !zap.Level.Enabled(zapcore.DebugLevel) ||
		cfg.Eviction.Concurrency != 4 || !reflect.DeepEqual(cfg.Eviction.TraitConcurrency, eviction.TraitLimits{"CUSTOM_NEW": 2, "CUSTOM_OTHER": 3}) ||
		!reflect.DeepEqual(cfg.Shared.AgentNamespaces, []string{"from-cli", "other"}) || cfg.Certificate.InterfaceIncludeRegex != "" {
		t.Fatalf("cfg=%+v zap=%+v err=%v", cfg, zap, err)
	}
}

func TestLoggingFlags(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	_, zap, _, err := parseConfig(t, "--zap-devel=false", "--zap-encoder=json", "--zap-log-level=debug", "--zap-stacktrace-level=error", "--zap-time-encoding=iso8601")
	if err != nil || zap.Development || zap.Level == nil || !zap.Level.Enabled(zapcore.DebugLevel) {
		t.Fatalf("zap=%+v err=%v", zap, err)
	}
}

func TestConfigurationEmptyMapAndRepeatedFlags(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
	cfg, _, _, err := parseConfig(t)
	if err != nil || len(cfg.Eviction.TraitConcurrency) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"ENV":1}`)
	cfg, _, _, err = parseConfig(t, "--eviction-trait-concurrency=")
	if err != nil || len(cfg.Eviction.TraitConcurrency) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	cfg, _, _, err = parseConfig(t, `--eviction-trait-concurrency={"FIRST":1}`, `--eviction-trait-concurrency={"FINAL":2}`)
	if err != nil || !reflect.DeepEqual(cfg.Eviction.TraitConcurrency, eviction.TraitLimits{"FINAL": 2}) {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigurationHelpAndValidation(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, help, err := parseConfig(t, "--help")
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected help, got %v", err)
	}
	for _, want := range []string{"EVICTION_CONCURRENCY", "zap-devel", "ONBOARDING_TIMEOUT"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q: %s", want, help)
		}
	}
	if strings.Contains(help, "[$-]") {
		t.Errorf("help exposes placeholder env variable: %s", help)
	}
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	if _, _, _, err := parseConfig(t); err == nil {
		t.Fatal("invalid environment accepted")
	}
	t.Setenv("EVICTION_CONCURRENCY", "1")
	for _, arg := range []string{
		"--eviction-concurrency=0", `--eviction-trait-concurrency={"CUSTOM_A":0}`,
		`--eviction-trait-concurrency={"":1}`, "--eviction-trait-concurrency=invalid",
		"--onboarding-timeout=-1m", "--certificate-namespace=", "--agent-namespaces=",
		"--zap-encoder=invalid", "--unknown-option",
	} {
		if _, _, _, err := parseConfig(t, arg); err == nil {
			t.Errorf("invalid or unsupported flag %q accepted", arg)
		}
	}
}

func TestUntaggedField(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("FUTURE_FIELD", "7")
	cfg := struct{ FutureField int }{}
	fields, err := sflags.ParseStruct(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	gflag.GenerateTo(fields, fs)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if err := parseEnv(fs, fields); err != nil || cfg.FutureField != 7 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	if err := fs.Parse([]string{"--future-field=8"}); err != nil || cfg.FutureField != 8 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestEveryOptionHasAFlag(t *testing.T) {
	clearConfigEnv(t)
	cfg := newOptions()
	fields, err := newParser(&cfg, flag.NewFlagSet("test", flag.ContinueOnError))
	if err != nil {
		t.Fatal(err)
	}
	var count func(reflect.Type) int
	count = func(typ reflect.Type) int {
		n := 0
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if !field.IsExported() || field.Tag.Get("flag") == "-" {
				continue
			}
			if field.Type.Kind() == reflect.Struct && !reflect.PointerTo(field.Type).Implements(reflect.TypeFor[sflags.Value]()) {
				n += count(field.Type)
				continue
			}
			n++
		}
		return n
	}
	if want := count(reflect.TypeFor[options]()); len(fields) != want {
		t.Fatalf("bound %d options, expected %d", len(fields), want)
	}
	for _, field := range fields {
		if len(field.EnvNames) != 1 || !strings.Contains(field.Usage, field.EnvNames[0]) {
			t.Errorf("%s has no documented environment variable", field.Name)
		}
	}
}

func TestVersionAndStandardFlagEnvironment(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	cfg, _, _, err := parseConfig(t, "--version")
	if err != nil || !cfg.Version {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("EVICTION_CONCURRENCY", "1")
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	t.Setenv("LEADER_ELECT", "true")
	t.Setenv("METRICS_SECURE", "false")
	cfg, _, _, err = parseConfig(t)
	if err != nil || cfg.LeaderElect || !cfg.MetricsSecure {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	cfg, _, _, err = parseConfig(t, "-leader-elect", "-zap-devel=false")
	if err != nil || !cfg.LeaderElect {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}
