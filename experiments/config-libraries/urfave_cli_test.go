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
	"context"
	"flag"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
	"github.com/urfave/sflags/gen/gcli"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
)

func parseUrfaveCLI(t *testing.T, args ...string) (sflagsOptions, ctrlzap.Options, bool, string, error) {
	t.Helper()
	cfg := sflagsOptions{CertificateInterfaceIncludeRegex: "default", EvictionConcurrency: 1}
	flags, err := gcli.ParseV3(&cfg)
	if err != nil {
		return cfg, ctrlzap.Options{}, false, "", err
	}
	original := flag.CommandLine
	flag.CommandLine = flag.NewFlagSet("manager", flag.ContinueOnError)
	defer func() { flag.CommandLine = original }()
	zap := ctrlzap.Options{Development: true}
	zap.BindFlags(flag.CommandLine)
	var output bytes.Buffer
	ran := false
	cmd := &cli.Command{
		Name:           "manager",
		Version:        "test",
		Flags:          flags,
		AllowExtFlags:  true,
		Writer:         &output,
		ErrWriter:      &output,
		ExitErrHandler: func(context.Context, *cli.Command, error) {},
		Action: func(context.Context, *cli.Command) error {
			ran = true
			return nil
		},
	}
	err = cmd.Run(context.Background(), append([]string{"manager"}, args...))
	return cfg, zap, ran, output.String(), err
}

func TestUrfaveCLIEmptyEnvIgnored(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	cfg, _, ran, _, err := parseUrfaveCLI(t)
	if err != nil || !ran || cfg.CertificateInterfaceIncludeRegex != "default" {
		t.Fatalf("cfg=%+v ran=%v err=%v", cfg, ran, err)
	}
	t.Log("the sflags GenericFlag adapter ignores the explicitly empty env value")
}

func TestUrfaveCLIOverrideLoggingHelpVersion(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	cfg, zap, ran, _, err := parseUrfaveCLI(t, "--eviction-concurrency=4", "--zap-devel=false", "--zap-encoder=json")
	if err != nil || !ran || cfg.EvictionConcurrency != 4 || zap.Development || zap.NewEncoder == nil {
		t.Fatalf("cfg=%+v zap=%+v ran=%v err=%v", cfg, zap, ran, err)
	}
	_, _, ran, output, err := parseUrfaveCLI(t, "--help")
	if err != nil || ran || strings.Contains(output, "zap-devel") || !strings.Contains(output, "EVICTION_CONCURRENCY") {
		t.Fatalf("help ran=%v err=%v output=%s", ran, err, output)
	}
	t.Log("logging flags parse but are blank in generated help")
	_, _, ran, output, err = parseUrfaveCLI(t, "--version")
	if err != nil || ran || !strings.Contains(output, "test") {
		t.Fatalf("version ran=%v err=%v output=%s", ran, err, output)
	}
}
