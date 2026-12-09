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
	"os"
	"strings"
	"testing"

	"github.com/ardanlabs/conf/v3"
)

type ardanOptions struct {
	CertificateInterfaceIncludeRegex string `conf:"default:^vlan_[0-9]+$,help:Interface filter"`
	EvictionConcurrency              int    `conf:"default:1,help:Migration limit"`
	FutureField                      int
}

func parseArdan(args ...string) (ardanOptions, string, error) {
	original := os.Args
	os.Args = append([]string{"manager"}, args...)
	defer func() { os.Args = original }()
	var cfg ardanOptions
	info, err := conf.ParseWithOptions("", &cfg, conf.WithStrictFlags())
	return cfg, info, err
}

func TestArdanInvalidEnvBlocksCLI(t *testing.T) {
	t.Setenv("EVICTION_CONCURRENCY", "invalid")
	_, _, err := parseArdan("--eviction-concurrency=4")
	if err == nil {
		t.Fatal("expected invalid environment to block the valid CLI override")
	}
	t.Logf("invalid environment blocks the valid CLI override: %v", err)
	_, info, err := parseArdan("--help")
	if !errors.Is(err, conf.ErrHelpWanted) || !strings.Contains(info, "EVICTION_CONCURRENCY") {
		t.Fatalf("help=%q err=%v", info, err)
	}
	_, _, err = parseArdan("--version")
	if !errors.Is(err, conf.ErrVersionWanted) {
		t.Fatalf("version err=%v", err)
	}
}

func TestArdanBareFieldsAndEmptyEnv(t *testing.T) {
	t.Setenv("CERTIFICATE_INTERFACE_INCLUDE_REGEX", "")
	t.Setenv("FUTURE_FIELD", "7")
	cfg, _, err := parseArdan()
	if err != nil || cfg.CertificateInterfaceIncludeRegex != "" || cfg.FutureField != 7 {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
	_, _, err = parseArdan("--zap-devel=false")
	if err == nil || !strings.Contains(err.Error(), "zap-devel") {
		t.Fatalf("standard logging flag unexpectedly accepted: %v", err)
	}
}
