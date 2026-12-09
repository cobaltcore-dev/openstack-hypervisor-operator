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

package computeservice

import (
	"testing"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

func TestDesiredComputeServiceState(t *testing.T) {
	tests := []struct {
		name        string
		maintenance string
		lifecycle   bool
		expected    desiredState
	}{
		{
			name:        "manual maintenance",
			maintenance: kvmv1.MaintenanceManual,
			lifecycle:   true,
			expected:    stateDisabled,
		},
		{
			name:        "auto maintenance",
			maintenance: kvmv1.MaintenanceAuto,
			lifecycle:   true,
			expected:    stateDisabled,
		},
		{
			name:        "termination maintenance",
			maintenance: kvmv1.MaintenanceTermination,
			lifecycle:   true,
			expected:    stateDisabled,
		},
		{
			// The HA service owns the service state.
			name:        "ha maintenance",
			maintenance: kvmv1.MaintenanceHA,
			lifecycle:   true,
			expected:    stateNoOpinion,
		},
		{
			name:        "unset maintenance",
			maintenance: kvmv1.MaintenanceUnset,
			lifecycle:   true,
			expected:    stateEnabled,
		},
		{
			// The flag is no longer consulted.
			name:        "unset maintenance with lifecycle disabled",
			maintenance: kvmv1.MaintenanceUnset,
			lifecycle:   false,
			expected:    stateEnabled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hv := &kvmv1.Hypervisor{
				Spec: kvmv1.HypervisorSpec{
					Maintenance:      tt.maintenance,
					LifecycleEnabled: tt.lifecycle,
				},
			}

			if got := desiredComputeServiceState(hv); got != tt.expected {
				t.Errorf("%s: desiredComputeServiceState() = %v, want %v", tt.name, got, tt.expected)
			}
		})
	}
}
