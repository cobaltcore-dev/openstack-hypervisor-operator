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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cristalhq/aconfig"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type aconfigOptions struct {
	CertificateInterfaceIncludeRegex string         `flag:"certificate-interface-include-regex" default:"^vlan_[0-9]+$" usage:"Interface filter"`
	EvictionConcurrency              int            `flag:"eviction-concurrency" default:"1" usage:"Concurrent migrations"`
	EvictionTraitConcurrency         map[string]int `flag:"eviction-trait-concurrency" usage:"Trait limits"`
	AgentNamespaces                  []string       `flag:"agent-namespaces" usage:"Agent namespaces"`
	OnboardingTimeout                time.Duration  `flag:"onboarding-timeout" default:"1h" usage:"Onboarding timeout"`
	FutureField                      int
}

func observeAconfig(newParser bool, env, args []string) (aconfigOptions, ctrlzap.Options, bool, string, error) {
	var cfg aconfigOptions
	var out bytes.Buffer
	loader := aconfig.LoaderFor(&cfg, aconfig.Config{NewParser: newParser, Args: args, Envs: env})
	fs := loader.Flags()
	fs.SetOutput(&out)
	z := ctrlzap.Options{Development: true}
	z.BindFlags(fs)
	var version bool
	fs.BoolVar(&version, "version", false, "Print version")
	err := fs.Parse(args)
	if err == nil && !version {
		err = loader.Load()
	}
	return cfg, z, version, out.String(), err
}

func TestAconfigModesObserved(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		args []string
	}{
		{"defaults and bare field", []string{"FUTURE_FIELD=17"}, []string{}},
		{"empty regex", []string{"CERTIFICATE_INTERFACE_INCLUDE_REGEX="}, []string{}},
		{"empty map", []string{"EVICTION_TRAIT_CONCURRENCY="}, []string{}},
		{"map and slice", []string{"EVICTION_TRAIT_CONCURRENCY=A:1,B:2", "AGENT_NAMESPACES=a,b"}, []string{}},
		{"invalid env overridden", []string{"EVICTION_CONCURRENCY=bad"}, []string{"--eviction-concurrency=4"}},
		{"map override", []string{"EVICTION_TRAIT_CONCURRENCY=A:1,B:2"}, []string{"--eviction-trait-concurrency=C:3"}},
		{"empty CLI", []string{"CERTIFICATE_INTERFACE_INCLUDE_REGEX=abc"}, []string{"--certificate-interface-include-regex="}},
		{"version invalid env", []string{"EVICTION_CONCURRENCY=bad"}, []string{"--version"}},
		{"help invalid env", []string{"EVICTION_CONCURRENCY=bad"}, []string{"--help"}},
		{"logging", []string{}, []string{"--zap-devel=false", "--zap-encoder=json", "--zap-log-level=debug"}},
	}
	for _, newParser := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("new=%v/%s", newParser, tc.name), func(t *testing.T) {
				cfg, z, version, help, err := observeAconfig(newParser, tc.env, tc.args)
				t.Logf("cfg=%+v version=%v zap-devel=%v err=%v help-shows-env=%v", cfg, version, z.Development, err, strings.Contains(help, "CERTIFICATE_INTERFACE_INCLUDE_REGEX"))
				if tc.name == "help invalid env" && err != flag.ErrHelp {
					t.Errorf("help returned %v", err)
				}
			})
		}
	}
}
