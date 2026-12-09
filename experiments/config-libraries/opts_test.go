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
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/jpillora/opts"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type optsConfig struct {
	CertificateInterfaceIncludeRegex string `help:"Interface filter"`
	EvictionConcurrency              int    `help:"Concurrent migrations"`
	FutureField                      int
}

func parseOpts(args ...string) (optsConfig, ctrlzap.Options, bool, string, error) {
	cfg := optsConfig{CertificateInterfaceIncludeRegex: "^vlan_[0-9]+$", EvictionConcurrency: 1}
	fs := flag.NewFlagSet("external", flag.ContinueOnError)
	leaderElect := fs.Bool("leader-elect", false, "Enable leader election")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(fs)
	p, err := opts.New(&cfg).UseEnv().EmbedFlagSet(fs).Version("test-version").ParseArgsError(append([]string{"manager"}, args...))
	return cfg, zap, *leaderElect, p.Help(), err
}

func TestOptsEmptyRegexEnvironment(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	cfg, _, _, _, err := parseOpts()
	if err != nil || cfg.CertificateInterfaceIncludeRegex != "^vlan_[0-9]+$" {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Log("empty environment variable was ignored")
}

func TestOptsFlagsAndEnvironment(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("FUTURE_FIELD", "7")
	cfg, zap, leader, help, err := parseOpts("--eviction-concurrency=4", "-leader-elect", "--zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.EvictionConcurrency != 4 || cfg.FutureField != 7 || zap.Development || !leader {
		t.Fatalf("cfg=%+v zap=%+v leader=%v err=%v", cfg, zap, leader, err)
	}
	if !strings.Contains(help, "EVICTION_CONCURRENCY") || !strings.Contains(help, "zap-devel") {
		t.Fatalf("help missing option information: %s", help)
	}
}

func TestOptsInvalidIntegerSuffix(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "4garbage")
	cfg, _, _, _, err := parseOpts()
	if err != nil || cfg.EvictionConcurrency != 4 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Log("invalid integer suffix was silently ignored")
}

func TestOptsUnsupportedMap(t *testing.T) {
	cfg := struct{ Traits map[string]int }{}
	_, err := opts.New(&cfg).UseEnv().ParseArgsError([]string{"manager"})
	if err == nil || !strings.Contains(err.Error(), "field type not supported: map") {
		t.Fatalf("err=%v", err)
	}
}

func TestOptsUnknownFlagErrorType(t *testing.T) {
	_, _, _, _, helpErr := parseOpts("--help")
	_, _, _, _, badErr := parseOpts("--this-is-not-a-flag")
	if helpErr == nil || badErr == nil || reflect.TypeOf(helpErr) != reflect.TypeOf(badErr) {
		t.Fatalf("help=%T:%v bad=%T:%v", helpErr, helpErr, badErr, badErr)
	}
	t.Logf("help and invalid flag both return %T", helpErr)
}

func TestOptsInvalidFlagExit(t *testing.T) {
	if os.Getenv("OPTS_EXIT_TEST_CHILD") == "1" {
		opts.New(&struct{ Count int }{}).ParseArgs([]string{"manager", "--not-a-flag"})
		os.Exit(42)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestOptsInvalidFlagExit$")
	child.Env = append(os.Environ(), "OPTS_EXIT_TEST_CHILD=1")
	output, err := child.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "unknown flag") {
		t.Fatalf("expected success exit and error message; err=%v output=%s", err, output)
	}
	t.Log("invalid flag exited with status 0")
}
