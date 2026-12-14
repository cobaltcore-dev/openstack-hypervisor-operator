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
	"errors"
	"flag"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/peterbourgon/ff/v4"
	"github.com/peterbourgon/ff/v4/ffhelp"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/eviction"
)

func parseConfig(t *testing.T, args ...string) (options, ctrlzap.Options, controllerFlags, error) {
	t.Helper()
	var cfg options
	std := flag.NewFlagSet("test", flag.ContinueOnError)
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(std)
	parser, err := newFlagSet(&cfg, std)
	if err == nil {
		err = ff.Parse(parser, args, ff.WithEnvVars())
	}
	return cfg, zap, parser, err
}

func TestConfigurationDefaultsAndEnvironment(t *testing.T) {
	t.Setenv("AGENT_NAMESPACES", "first,second")
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"CUSTOM_A":1,"CUSTOM_B":2}`)
	t.Setenv("METRICS_SECURE", "false")
	cfg, _, _, err := parseConfig(t)
	if err != nil || cfg.Certificate.Namespace != "monsoon3" || cfg.Certificate.InterfaceIncludeRegex != "" ||
		cfg.Eviction.Concurrency != 1 || cfg.NodeLifecycle.OnboardingTimeout != time.Hour || !cfg.MetricsSecure ||
		!reflect.DeepEqual(cfg.Eviction.TraitConcurrency, eviction.TraitLimits{"CUSTOM_A": 1, "CUSTOM_B": 2}) ||
		!reflect.DeepEqual([]string(cfg.Shared.AgentNamespaces), []string{"first", "second"}) {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigurationCLIOverrideAndLogging(t *testing.T) {
	t.Setenv("AGENT_NAMESPACES", "env")
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "invalid")
	cfg, zap, _, err := parseConfig(t, "--eviction-concurrency=4", `--eviction-trait-concurrency={"CUSTOM_A":2}`,
		"--agent-namespaces=from-cli", "-leader-elect", "-zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.Eviction.Concurrency != 4 || !cfg.LeaderElect || zap.Development || zap.NewEncoder == nil ||
		!reflect.DeepEqual(cfg.Eviction.TraitConcurrency, eviction.TraitLimits{"CUSTOM_A": 2}) ||
		!reflect.DeepEqual([]string(cfg.Shared.AgentNamespaces), []string{"from-cli"}) {
		t.Fatalf("cfg=%+v zap=%+v err=%v", cfg, zap, err)
	}
}

func TestEmptyEqualsConsumesNextFlag(t *testing.T) {
	t.Setenv("AGENT_NAMESPACES", "monsoon3")
	cfg, _, _, err := parseConfig(t, "--certificate-interface-include-regex=", "--leader-elect")
	if err != nil || cfg.Certificate.InterfaceIncludeRegex != "--leader-elect" || cfg.LeaderElect {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Log("the empty value consumed the following flag")
}

func TestHelpAndVersionWithInvalidEnvironment(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, parser, err := parseConfig(t, "--help")
	if !errors.Is(err, ff.ErrHelp) {
		t.Fatalf("help err=%v", err)
	}
	help := ffhelp.Flags(parser.FlagSet).String()
	for _, name := range []string{"eviction-concurrency", "zap-devel"} {
		if !strings.Contains(help, name) {
			t.Errorf("help is missing %q", name)
		}
	}

	var cfg options
	std := flag.NewFlagSet("test", flag.ContinueOnError)
	version := errors.New("version requested")
	std.BoolFunc("version", "Print version", func(value string) error {
		if value == "true" {
			return version
		}
		return nil
	})
	parser, err = newFlagSet(&cfg, std)
	if err != nil {
		t.Fatal(err)
	}
	if err = ff.Parse(parser, []string{"--version"}, ff.WithEnvVars()); !errors.Is(err, version) {
		t.Fatalf("version err=%v", err)
	}
}

func TestUntaggedFieldIsSkipped(t *testing.T) {
	cfg := struct{ FutureField int }{}
	fs := ff.NewFlagSet("test")
	if err := fs.AddStruct(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := ff.Parse(fs, []string{"--future-field=7"}); err == nil {
		t.Fatal("expected the untagged field to be skipped")
	}
}
