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
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/itzg/go-flagsfiller"
)

type concurrentTextValue string

func (v *concurrentTextValue) UnmarshalText(text []byte) error {
	*v = concurrentTextValue(text)
	return nil
}

func TestFlagsfillerConcurrentTextRegistration(t *testing.T) {
	if os.Getenv("RUN_FLAGSFILLER_RACE") == "" {
		t.Skip("run separately with the race detector")
	}
	const count = 32
	start := make(chan struct{})
	errs := make(chan error, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			var cfg struct{ Value concurrentTextValue }
			fs := flag.NewFlagSet(fmt.Sprintf("test-%d", i), flag.ContinueOnError)
			if err := flagsfiller.New().Fill(fs, &cfg); err != nil {
				errs <- err
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
