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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"reflect"
	"testing"

	"github.com/peterbourgon/ff/v4"
	"github.com/peterbourgon/ff/v4/ffval"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type ffJSONTraits map[string]int

func (v *ffJSONTraits) String() string {
	b, _ := json.Marshal(*v)
	return string(b)
}

func (v *ffJSONTraits) Set(s string) error {
	var next ffJSONTraits
	if s != "" {
		if err := json.Unmarshal([]byte(s), &next); err != nil {
			return err
		}
	}
	*v = next
	return nil
}

type ffJSONConfig struct {
	Include     string             `ff:"long=certificate-interface-include-regex|default='^vlan_[0-9]+$'|usage=interface filter"`
	Concurrency int                `ff:"long=eviction-concurrency|default=1|usage=migration limit"`
	Traits      ffJSONTraits       `ff:"long=eviction-trait-concurrency|nodefault|usage=JSON trait limits"`
	Namespaces  ffval.List[string] `ff:"long=agent-namespaces|usage=agent namespaces"`
}

func parseFFJSON(args ...string) (ffJSONConfig, ctrlzap.Options, bool, error) {
	var cfg ffJSONConfig
	std := flag.NewFlagSet("standard", flag.ContinueOnError)
	leader := std.Bool("leader-elect", false, "Enable leader election")
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(std)
	app := ff.NewFlagSet("options")
	err := app.AddStruct(&cfg)
	fs := ff.NewFlagSetFrom("manager", std).SetParent(app)
	if err == nil {
		err = ff.Parse(fs, args, ff.WithEnvVars())
	}
	return cfg, zap, *leader, err
}

func TestFFJSONEnvAndOverride(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"OLD":1}`)
	t.Setenv("AGENT_NAMESPACES", "first,second")
	cfg, zap, leader, err := parseFFJSON("--eviction-concurrency=4", `--eviction-trait-concurrency={"NEW":3}`, "-leader-elect", "-zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.Include != "" || cfg.Concurrency != 4 || zap.Development || !leader ||
		!reflect.DeepEqual(cfg.Traits, ffJSONTraits{"NEW": 3}) || !reflect.DeepEqual(cfg.Namespaces.Get(), []string{"first,second"}) {
		t.Fatalf("cfg=%+v zap=%+v leader=%v err=%v", cfg, zap, leader, err)
	}
}

func TestFFJSONEmptyValues(t *testing.T) {
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "")
	cfg, _, _, err := parseFFJSON()
	if err != nil || len(cfg.Traits) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "env")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", `{"OLD":1}`)
	cfg, _, _, err = parseFFJSON("--certificate-interface-include-regex", "", "--eviction-trait-concurrency", "")
	if err != nil || cfg.Include != "" || len(cfg.Traits) != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestFFJSONEmptyEqualsConsumesNextFlag(t *testing.T) {
	var cfg ffJSONConfig
	std := flag.NewFlagSet("standard", flag.ContinueOnError)
	leader := std.Bool("leader-elect", false, "Enable leader election")
	app := ff.NewFlagSet("options")
	if err := app.AddStruct(&cfg); err != nil {
		t.Fatal(err)
	}
	fs := ff.NewFlagSetFrom("manager", std).SetParent(app)
	if err := ff.Parse(fs, []string{"--certificate-interface-include-regex=", "--leader-elect"}); err != nil {
		t.Fatal(err)
	}
	if cfg.Include != "--leader-elect" || *leader {
		t.Fatalf("include=%q leader=%v", cfg.Include, *leader)
	}
	t.Log("empty = consumed the next flag as a value")
}

func TestFFJSONVersionCallback(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	var cfg ffJSONConfig
	std := flag.NewFlagSet("standard", flag.ContinueOnError)
	versionRequested := fmt.Errorf("version requested")
	std.BoolFunc("version", "Print version", func(value string) error {
		if value == "true" {
			return versionRequested
		}
		return nil
	})
	fs := ff.NewFlagSet("manager").SetParent(ff.NewFlagSetFrom("standard", std))
	if err := fs.AddStruct(&cfg); err != nil {
		t.Fatal(err)
	}
	err := ff.Parse(fs, []string{"--version"}, ff.WithEnvVars())
	if !errors.Is(err, versionRequested) {
		t.Fatalf("version callback did not stop parsing: %v", err)
	}
}
