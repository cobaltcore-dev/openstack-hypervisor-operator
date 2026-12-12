/*
SPDX-FileCopyrightText: Copyright 2024 SAP SE or an SAP affiliate company and cobaltcore-dev contributors
SPDX-FileCopyrightText: Copyright Gophercloud authors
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

/* Temporary workaround until gophercloud v3 has been released.
 * Functions and structs copied from:
 * https://github.com/gophercloud/gophercloud/tree/main/openstack/compute/v2/services
 * and renamed to contain "Service".
 */

package openstack

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/hypervisors"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/services"
)

type UpdateServiceOpts struct {
	// Status represents the new service status. One of enabled or disabled.
	Status services.ServiceStatus `json:"status,omitempty"`

	// DisabledReason represents the reason for disabling a service.
	DisabledReason string `json:"disabled_reason,omitempty"`

	// ForcedDown is a manual override to tell nova that the service in question
	// has been fenced manually by the operations team.
	ForcedDown *bool `json:"forced_down,omitempty"`
}

// ToServiceUpdateMap formats an UpdateServiceOpts structure into a request body.
func (opts UpdateServiceOpts) ToServiceUpdateMap() (map[string]any, error) {
	return gophercloud.BuildRequestBody(opts, "")
}

// CurrentServiceID resolves the compute service that Nova currently
// associates with the hypervisor. The hypervisor show response resolves the
// service by host, so this stays correct even while compute_nodes.service_id
// catches up after a service was recreated.
func CurrentServiceID(ctx context.Context, sc *gophercloud.ServiceClient, hypervisorID string) (string, error) {
	if hypervisorID == "" {
		return "", errors.New("cannot resolve the compute service without a hypervisor ID")
	}

	hv, err := hypervisors.Get(ctx, sc, hypervisorID).Extract()
	if err != nil {
		return "", err
	}
	if hv.Service.ID == "" {
		return "", fmt.Errorf("hypervisor %s has no compute service", hypervisorID)
	}
	return hv.Service.ID, nil
}

// UpdateService updates the compute service identified by serviceID. If
// serviceID is empty or stale, it resolves the current service via
// hypervisorID and retries once.
func UpdateService(ctx context.Context, sc *gophercloud.ServiceClient, serviceID, hypervisorID string, opts services.UpdateOptsBuilder) (*services.Service, error) {
	id := serviceID
	if id == "" {
		var err error
		if id, err = CurrentServiceID(ctx, sc, hypervisorID); err != nil {
			return nil, err
		}
	}

	svc, err := services.Update(ctx, sc, id, opts).Extract()
	if !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		return svc, err
	}

	currentID, lookupErr := CurrentServiceID(ctx, sc, hypervisorID)
	if lookupErr != nil {
		return nil, lookupErr
	}
	if currentID == id {
		return svc, err
	}
	return services.Update(ctx, sc, currentID, opts).Extract()
}

// DeleteService deletes the compute service identified by serviceID. If
// serviceID is empty or stale, it resolves the current service via
// hypervisorID and retries once. An already absent service is not an error.
func DeleteService(ctx context.Context, sc *gophercloud.ServiceClient, serviceID, hypervisorID string) error {
	id := serviceID
	if id == "" {
		var err error
		if id, err = CurrentServiceID(ctx, sc, hypervisorID); err != nil {
			return ignoreNotFound(err)
		}
	}

	err := services.Delete(ctx, sc, id).ExtractErr()
	if !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		return err
	}

	currentID, lookupErr := CurrentServiceID(ctx, sc, hypervisorID)
	if lookupErr != nil {
		return ignoreNotFound(lookupErr)
	}
	if currentID == id {
		return nil
	}
	return ignoreNotFound(services.Delete(ctx, sc, currentID).ExtractErr())
}

func ignoreNotFound(err error) error {
	if gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		return nil
	}
	return err
}
