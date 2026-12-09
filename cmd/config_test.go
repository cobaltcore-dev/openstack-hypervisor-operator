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

	"go.uber.org/zap/zapcore"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func clearConfigurationEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"LABEL_SELECTOR", "AGENT_NAMESPACES", "CERTIFICATE_NAMESPACE", "CERTIFICATE_ISSUER_NAME",
		"CERTIFICATE_INTERFACE_INCLUDE_REGEX", "CERTIFICATE_INTERFACE_EXCLUDE_REGEX",
		"EVICTION_CONCURRENCY", "EVICTION_TRAIT_CONCURRENCY", "ONBOARDING_TIMEOUT", "FUTURE_FIELD", "FUTURE_SWITCH",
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

func parseConfiguration(t *testing.T, args ...string) (options, bool, ctrlzap.Options, string, error) {
	t.Helper()
	var cfg options
	var output bytes.Buffer
	fs := flag.NewFlagSet("manager", flag.ContinueOnError)
	fs.SetOutput(&output)
	leaderElect := fs.Bool("leader-elect", false, "Enable leader election")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)
	finish, err := bindOptions(fs, &cfg)
	if err == nil {
		err = fs.Parse(args)
	}
	if err == nil {
		err = finish()
	}
	return cfg, *leaderElect, zap, output.String(), err
}

func TestConfigurationDefaults(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	cfg, _, _, _, err := parseConfiguration(t)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Certificate.Namespace != "monsoon3" || cfg.Certificate.IssuerName != "nova-hypervisor-agents-ca-issuer" ||
		cfg.Certificate.InterfaceIncludeRegex != `^vlan_[0-9]+$` || cfg.Certificate.InterfaceExcludeRegex != "" ||
		cfg.Eviction.Concurrency != 1 || len(cfg.Eviction.TraitConcurrency) != 0 || cfg.NodeLifecycle.OnboardingTimeout != time.Hour {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestConfigurationEnvironment(t *testing.T) {
	clearConfigurationEnv(t)
	for name, value := range map[string]string{
		"LABEL_SELECTOR":                      "environment=true",
		"AGENT_NAMESPACES":                    "alpha, beta,alpha, ,gamma",
		"CERTIFICATE_NAMESPACE":               "tenant",
		"CERTIFICATE_ISSUER_NAME":             "issuer",
		"CERTIFICATE_INTERFACE_INCLUDE_REGEX": "",
		"CERTIFICATE_INTERFACE_EXCLUDE_REGEX": "lo",
		"EVICTION_CONCURRENCY":                "4",
		"EVICTION_TRAIT_CONCURRENCY":          "CUSTOM_A=1,CUSTOM_B=2",
		"ONBOARDING_TIMEOUT":                  "75m",
	} {
		t.Setenv(name, value)
	}
	cfg, _, _, _, err := parseConfiguration(t)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Shared.LabelSelector != "environment=true" || !reflect.DeepEqual(cfg.Shared.AgentNamespaces, []string{"alpha", "beta", "gamma"}) ||
		cfg.Certificate.Namespace != "tenant" || cfg.Certificate.IssuerName != "issuer" ||
		cfg.Certificate.InterfaceIncludeRegex != "" || cfg.Certificate.InterfaceExcludeRegex != "lo" ||
		cfg.Eviction.Concurrency != 4 || !reflect.DeepEqual(cfg.Eviction.TraitConcurrency, map[string]int{"CUSTOM_A": 1, "CUSTOM_B": 2}) ||
		cfg.NodeLifecycle.OnboardingTimeout != 75*time.Minute {
		t.Fatalf("unexpected configuration: %+v", cfg)
	}
}

func TestConfigurationFlagPrecedence(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("AGENT_NAMESPACES", "from-env")
	t.Setenv("EVICTION_CONCURRENCY", "not-a-number")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "not-a-map")
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "nonempty")
	cfg, leader, zap, _, err := parseConfiguration(t,
		"-leader-elect", "--eviction-concurrency=4", "--eviction-trait-concurrency=CUSTOM_NEW=2,CUSTOM_OTHER=3",
		"--agent-namespaces=from-cli,other", "--certificate-interface-include-regex=", "--zap-devel=false", "--zap-encoder=json",
	)
	if err != nil || !leader || zap.Development || cfg.Eviction.Concurrency != 4 ||
		!reflect.DeepEqual(cfg.Eviction.TraitConcurrency, map[string]int{"CUSTOM_NEW": 2, "CUSTOM_OTHER": 3}) ||
		!reflect.DeepEqual(cfg.Shared.AgentNamespaces, []string{"from-cli", "other"}) || cfg.Certificate.InterfaceIncludeRegex != "" {
		t.Fatalf("cfg=%+v leader=%v zap-devel=%v err=%v", cfg, leader, zap.Development, err)
	}
}

func TestConfigurationEmptyTraitMap(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
	cfg, _, _, _, err := parseConfiguration(t)
	if err != nil || len(cfg.Eviction.TraitConcurrency) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "CUSTOM_A=1")
	cfg, _, _, _, err = parseConfiguration(t, "--eviction-trait-concurrency=")
	if err != nil || len(cfg.Eviction.TraitConcurrency) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigurationRepeatedFlags(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("AGENT_NAMESPACES", "env")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "ENV=1")
	cfg, _, _, _, err := parseConfiguration(t,
		"--agent-namespaces=first", "--agent-namespaces=second,third",
		"--eviction-trait-concurrency=invalid", "--eviction-trait-concurrency=FINAL=2",
	)
	if err != nil || !reflect.DeepEqual(cfg.Shared.AgentNamespaces, []string{"second", "third"}) ||
		!reflect.DeepEqual(cfg.Eviction.TraitConcurrency, map[string]int{"FINAL": 2}) {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestTraitLimitIntegerSyntax(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	cfg, _, _, _, err := parseConfiguration(t, "--eviction-trait-concurrency=CUSTOM_A=010")
	if err != nil || cfg.Eviction.TraitConcurrency["CUSTOM_A"] != 8 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigurationHelpAndInvalidValues(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, _, help, err := parseConfiguration(t, "--help")
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected help, got %v", err)
	}
	for _, want := range []string{"CERTIFICATE_INTERFACE_INCLUDE_REGEX", "EVICTION_TRAIT_CONCURRENCY", "ONBOARDING_TIMEOUT", "zap-devel", "default 1h"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q: %s", want, help)
		}
	}
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	if _, _, _, _, err := parseConfiguration(t); err == nil {
		t.Fatal("invalid environment was accepted")
	}
	if _, _, _, _, err := parseConfiguration(t, "--eviction-concurrency=1", "--zap-encoder=invalid"); err == nil {
		t.Fatal("invalid logging flag was accepted")
	}
}

func TestConfigurationValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"zero concurrency", []string{"--eviction-concurrency=0"}},
		{"zero trait limit", []string{"--eviction-trait-concurrency=CUSTOM_A=0"}},
		{"invalid trait limit", []string{"--eviction-trait-concurrency=CUSTOM_A=invalid"}},
		{"empty trait name", []string{"--eviction-trait-concurrency==1"}},
		{"negative timeout", []string{"--onboarding-timeout=-1m"}},
		{"empty certificate namespace", []string{"--certificate-namespace="}},
		{"empty agent namespaces", []string{"--agent-namespaces="}},
		{"unknown option", []string{"--unknown-option"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearConfigurationEnv(t)
			t.Setenv("AGENT_NAMESPACES", "monsoon3")
			if _, _, _, _, err := parseConfiguration(t, tc.args...); err == nil {
				t.Fatal("invalid configuration was accepted")
			}
		})
	}
}

func TestStandardBooleanFlags(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	var cfg options
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	secure := fs.Bool("metrics-secure", true, "Serve HTTPS")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)
	finish, err := bindOptions(fs, &cfg)
	if err == nil {
		err = fs.Parse([]string{"--metrics-secure=false", "--zap-devel=false", "--zap-encoder=json", "--zap-log-level=debug", "--zap-stacktrace-level=error", "--zap-time-encoding=iso8601"})
	}
	if err == nil {
		err = finish()
	}
	if err != nil || *secure || zap.Development || zap.Level == nil || !zap.Level.Enabled(zapcore.DebugLevel) {
		t.Fatalf("secure=%v zap=%+v err=%v", *secure, zap, err)
	}
}

func TestAutomaticFieldBinding(t *testing.T) {
	clearConfigurationEnv(t)
	t.Setenv("FUTURE_FIELD", "9")
	cfg := struct {
		FutureField  int
		FutureSwitch bool
	}{}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	finish, err := bindOptions(fs, &cfg)
	if err == nil {
		err = fs.Parse(nil)
	}
	if err == nil {
		err = finish()
	}
	if err != nil || cfg.FutureField != 9 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	if fs.Lookup("future-field") == nil {
		t.Fatal("field has no flag")
	}

	t.Setenv("FUTURE_FIELD", "invalid")
	cfg.FutureField = 0
	fs = flag.NewFlagSet("test", flag.ContinueOnError)
	finish, err = bindOptions(fs, &cfg)
	if err == nil {
		err = fs.Parse([]string{"--future-field=11", "--future-switch"})
	}
	if err == nil {
		err = finish()
	}
	if err != nil || cfg.FutureField != 11 || !cfg.FutureSwitch {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	if _, err := bindOptions(flag.NewFlagSet("test", flag.ContinueOnError), &struct{ Bad chan int }{}); err == nil {
		t.Fatal("unsupported field was silently ignored")
	}
}
