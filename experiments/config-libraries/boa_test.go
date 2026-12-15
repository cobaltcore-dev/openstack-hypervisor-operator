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
	"io"
	"reflect"
	"testing"

	"github.com/GiGurra/boa/pkg/boa"
	"github.com/spf13/cobra"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

type boaOptions struct {
	CertificateInterfaceIncludeRegex string         `default:"^vlan_[0-9]+$" descr:"Interface filter"`
	EvictionConcurrency              int            `default:"1" descr:"Migration limit"`
	EvictionTraitConcurrency         map[string]int `optional:"true" descr:"Trait limits"`
}

func parseBOA(args ...string) (boaOptions, ctrlzap.Options, error) {
	var cfg boaOptions
	std := flag.NewFlagSet("standard", flag.ContinueOnError)
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(std)
	cmd, err := (boa.CmdT[boaOptions]{
		Use:         "manager",
		Params:      &cfg,
		ParamEnrich: boa.ParamEnricherCombine(boa.ParamEnricherDefault, boa.ParamEnricherEnv),
		RunFunc:     func(*boaOptions, *cobra.Command, []string) {},
	}).ToCobraE()
	if err != nil {
		return cfg, zap, err
	}
	cmd.Flags().AddGoFlagSet(std)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	cmd.SetArgs(args)
	err = cmd.Execute()
	return cfg, zap, err
}

func TestBOAEmptyEnvironmentAndCLIOverride(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	t.Setenv("EVICTION_TRAIT_CONCURRENCY", "OLD=1")
	cfg, zap, err := parseBOA("--eviction-concurrency=4", "--eviction-trait-concurrency=NEW=3", "--zap-devel=false", "--zap-encoder=json")
	if err != nil || cfg.CertificateInterfaceIncludeRegex != "^vlan_[0-9]+$" || cfg.EvictionConcurrency != 4 ||
		zap.Development || zap.NewEncoder == nil || !reflect.DeepEqual(cfg.EvictionTraitConcurrency, map[string]int{"NEW": 3}) {
		t.Fatalf("cfg=%+v zap=%+v err=%v", cfg, zap, err)
	}
	t.Log("the empty environment value was ignored")
}
