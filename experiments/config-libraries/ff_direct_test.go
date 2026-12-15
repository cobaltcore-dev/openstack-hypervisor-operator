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
	"errors"
	"flag"
	"strings"
	"testing"

	"github.com/peterbourgon/ff/v4"
	"github.com/peterbourgon/ff/v4/ffhelp"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type ffConfig struct {
	CertificateInterfaceIncludeRegex string `ff:"long=certificate-interface-include-regex|default='^vlan_[0-9]+$'|usage=interface filter"`
	EvictionConcurrency              int    `ff:"long=eviction-concurrency|default=1|usage=concurrent migrations"`
	FutureField                      int
}

func parseFF(args ...string) (ffConfig, ctrlzap.Options, bool, bool, string, error) {
	var cfg ffConfig
	std := flag.NewFlagSet("standard", flag.ContinueOnError)
	leader := std.Bool("leader-elect", false, "Enable leader election")
	version := std.Bool("version", false, "Print version")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(std)
	fs := ff.NewFlagSet("manager").SetParent(ff.NewFlagSetFrom("standard", std))
	err := fs.AddStruct(&cfg)
	if err == nil {
		err = ff.Parse(fs, args, ff.WithEnvVars())
	}
	return cfg, zap, *leader, *version, ffhelp.Flags(fs).String(), err
}

func TestFFDirectLoggingAndPrecedence(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	cfg, zap, leader, _, help, err := parseFF("--eviction-concurrency=4", "--leader-elect", "--zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.EvictionConcurrency != 4 || zap.Development || !leader {
		t.Fatalf("cfg=%+v zap=%+v leader=%v err=%v", cfg, zap, leader, err)
	}
	if !strings.Contains(help, "zap-devel") {
		t.Fatalf("logging flags missing from help: %s", help)
	}
	if strings.Contains(help, "EVICTION_CONCURRENCY") {
		t.Fatal("unexpected automatic environment documentation")
	}
	t.Log("help does not document environment names")
}

func TestFFDirectEmptyValues(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	cfg, _, _, _, _, err := parseFF()
	if err != nil || cfg.CertificateInterfaceIncludeRegex != "" {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "env")
	_, _, _, _, _, err = parseFF("--certificate-interface-include-regex=")
	if err == nil {
		t.Fatal("expected empty CLI argument to be rejected")
	}
	t.Logf("empty CLI string rejected: %v", err)
}

func TestFFDirectDiscoveryAndMaps(t *testing.T) {
	t.Setenv("FUTURE_FIELD", "7")
	cfg, _, _, _, _, err := parseFF()
	if err != nil || cfg.FutureField != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	fs := ff.NewFlagSet("test")
	options := struct {
		Traits map[string]int `ff:"long=traits|usage=trait limits"`
	}{}
	if err = fs.AddStruct(&options); err == nil {
		t.Fatal("expected unsupported map error")
	}
	t.Logf("untagged field was skipped; typed map rejected: %v", err)
}

func TestFFDirectHelpVersionAndSingleDash(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, _, _, _, err := parseFF("--help")
	if !errors.Is(err, ff.ErrHelp) {
		t.Fatalf("help err=%v", err)
	}
	_, _, _, version, _, err := parseFF("--version")
	if !version || err == nil {
		t.Fatalf("version=%v err=%v", version, err)
	}
	t.Logf("version does not bypass invalid environment: %v", err)
	_, _, _, _, _, err = parseFF("-leader-elect")
	if err == nil {
		t.Fatal("expected single-dash long flag to be rejected")
	}
	t.Logf("single-dash long flag rejected: %v", err)
}
