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
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
)

type kongOptions struct {
	CertificateInterfaceIncludeRegex string         `default:"^vlan_[0-9]+$" help:"Interface filter"`
	EvictionConcurrency              int            `default:"1" help:"Concurrent migrations"`
	EvictionTraitConcurrency         map[string]int `mapsep:"," help:"Trait limits"`
	AgentNamespaces                  []string       `help:"Agent namespaces"`
	OnboardingTimeout                time.Duration  `default:"1h" help:"Onboarding timeout"`
	MetricsSecure                    bool           `default:"true"`
	LeaderElect                      bool
	FutureField                      int
}

func TestKongResolverObserved(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		args []string
	}{
		{"defaults and bare field", map[string]string{"FUTURE_FIELD": "17"}, nil},
		{"empty regex", map[string]string{"CERTIFICATE_INTERFACE_INCLUDE_REGEX": ""}, nil},
		{"empty map", map[string]string{"EVICTION_TRAIT_CONCURRENCY": ""}, nil},
		{"map and slice", map[string]string{"EVICTION_TRAIT_CONCURRENCY": "A=1,B=2", "AGENT_NAMESPACES": "a,b"}, nil},
		{"invalid env overridden", map[string]string{"EVICTION_CONCURRENCY": "bad"}, []string{"--eviction-concurrency=4"}},
		{"invalid env not overridden", map[string]string{"EVICTION_CONCURRENCY": "bad"}, nil},
		{"map override", map[string]string{"EVICTION_TRAIT_CONCURRENCY": "A=1,B=2"}, []string{"--eviction-trait-concurrency=C=3"}},
		{"invalid env map overridden", map[string]string{"EVICTION_TRAIT_CONCURRENCY": "bad"}, []string{"--eviction-trait-concurrency=C=3"}},
		{"empty map flag", map[string]string{"EVICTION_TRAIT_CONCURRENCY": "A=1"}, []string{"--eviction-trait-concurrency="}},
		{"empty regex flag", map[string]string{"CERTIFICATE_INTERFACE_INCLUDE_REGEX": "abc"}, []string{"--certificate-interface-include-regex="}},
		{"bool flag false", nil, []string{"--metrics-secure=false"}},
		{"single dash long", nil, []string{"-leader-elect"}},
	}
	for _, useResolver := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("resolver=%v/%s", useResolver, tc.name), func(t *testing.T) {
				for name, value := range tc.env {
					t.Setenv(name, value)
				}
				var cfg kongOptions
				var output bytes.Buffer
				opts := []kong.Option{kong.DefaultEnvars(""), kong.Writers(&output, &output), kong.Exit(func(int) {})}
				if useResolver {
					opts = append(opts, kong.Resolvers(kong.ResolverFunc(func(*kong.Context, *kong.Path, *kong.Flag) (any, error) { return nil, nil })))
				}
				parser, err := kong.New(&cfg, opts...)
				if err == nil {
					_, err = parser.Parse(tc.args)
				}
				t.Logf("cfg=%+v err=%v", cfg, err)
				if tc.name == "defaults and bare field" && (err != nil || cfg.FutureField != 17) {
					t.Errorf("field not bound")
				}
				if tc.name == "map override" && err == nil && !reflect.DeepEqual(cfg.EvictionTraitConcurrency, map[string]int{"C": 3}) {
					t.Errorf("map not replaced: %+v", cfg.EvictionTraitConcurrency)
				}
				if tc.name == "empty regex" && (err != nil || cfg.CertificateInterfaceIncludeRegex != "") {
					t.Errorf("empty regex lost")
				}
				if tc.name == "invalid env overridden" && useResolver && (err != nil || cfg.EvictionConcurrency != 4) {
					t.Errorf("CLI did not override invalid env")
				}
				if strings.Contains(output.String(), "panic") {
					t.Fatal(output.String())
				}
			})
		}
	}
}
