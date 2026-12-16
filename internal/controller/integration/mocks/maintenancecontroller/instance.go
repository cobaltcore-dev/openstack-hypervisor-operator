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

// Package maintenancecontroller provides a mock instance of
// sapcc/maintenance-controller. It applies the same Hypervisor and Node
// mutations as the configured profiles, without running the upstream binary.
package maintenancecontroller

import (
	"context"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

const (
	maintenanceApprovedLabel = "metal.ironcore.dev/maintenance-approved"
	selectedForUpdateLabel   = "node.machine.sapcloud.io/selected-for-update"
	candidateForUpdateLabel  = "node.machine.sapcloud.io/candidate-for-update"
	decommissionFinalizer    = "cobaltcore.cloud.sap/decommission-hypervisor"
)

type Profile string

const (
	MetalMaintenance          Profile = "metal-maintenance"
	GardenerUpdate            Profile = "gardener-update"
	DecommissionOnTermination Profile = "decommission-on-termination"
)

type Action struct {
	Profile Profile
	Trigger string
}

type Instance struct {
	client client.Client

	mu      sync.Mutex
	actions []Action
}

func New(c client.Client) *Instance {
	return &Instance{client: c}
}

func (i *Instance) SetHypervisorMaintenance(ctx context.Context, node string, profile Profile, maintenance string) error {
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		hv := &kvmv1.Hypervisor{}
		if err := i.client.Get(ctx, types.NamespacedName{Name: node}, hv); err != nil {
			return err
		}
		hv.Spec.Maintenance = maintenance
		return i.client.Update(ctx, hv)
	}); err != nil {
		return err
	}
	i.record(profile, "set_hypervisor_maintenance_"+maintenance)
	return nil
}

func (i *Instance) MarkMaintenanceApproved(ctx context.Context, node string, profile Profile) error {
	if err := i.updateNode(ctx, node, func(node *corev1.Node) {
		node.Labels[maintenanceApprovedLabel] = "true"
	}); err != nil {
		return err
	}
	i.record(profile, "set_maintenance_approved")
	return nil
}

func (i *Instance) ClearMaintenanceApproved(ctx context.Context, node string, profile Profile) error {
	if err := i.updateNode(ctx, node, func(node *corev1.Node) {
		delete(node.Labels, maintenanceApprovedLabel)
	}); err != nil {
		return err
	}
	i.record(profile, "unset_maintenance_approved")
	return nil
}

func (i *Instance) MarkSelectedForUpdate(ctx context.Context, node string, profile Profile) error {
	if err := i.updateNode(ctx, node, func(node *corev1.Node) {
		node.Labels[selectedForUpdateLabel] = "true"
		delete(node.Labels, candidateForUpdateLabel)
	}); err != nil {
		return err
	}
	i.record(profile, "selected_for_update")
	return nil
}

func (i *Instance) AddDecommissionFinalizer(ctx context.Context, node string) error {
	if err := i.updateNode(ctx, node, func(node *corev1.Node) {
		if !slices.Contains(node.Finalizers, decommissionFinalizer) {
			node.Finalizers = append(node.Finalizers, decommissionFinalizer)
		}
	}); err != nil {
		return err
	}
	i.record(DecommissionOnTermination, "add_finalizer_decommission")
	return nil
}

func (i *Instance) RemoveDecommissionFinalizer(ctx context.Context, node string) error {
	if err := i.updateNode(ctx, node, func(node *corev1.Node) {
		filtered := node.Finalizers[:0]
		for _, f := range node.Finalizers {
			if f != decommissionFinalizer {
				filtered = append(filtered, f)
			}
		}
		node.Finalizers = filtered
	}); err != nil {
		return err
	}
	i.record(DecommissionOnTermination, "remove_finalizer_decommission")
	return nil
}

func (i *Instance) SetCandidateForUpdate(ctx context.Context, node string, candidate bool) error {
	return i.updateNode(ctx, node, func(node *corev1.Node) {
		if candidate {
			node.Labels[candidateForUpdateLabel] = "true"
		} else {
			delete(node.Labels, candidateForUpdateLabel)
		}
	})
}

func (i *Instance) SetMaintenanceNeeded(ctx context.Context, node string, needed bool) error {
	return i.updateNode(ctx, node, func(node *corev1.Node) {
		if needed {
			node.Labels["metal.ironcore.dev/maintenance-needed"] = "true"
		} else {
			delete(node.Labels, "metal.ironcore.dev/maintenance-needed")
		}
	})
}

func (i *Instance) updateNode(ctx context.Context, name string, mutate func(*corev1.Node)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node := &corev1.Node{}
		if err := i.client.Get(ctx, types.NamespacedName{Name: name}, node); err != nil {
			return err
		}
		mutate(node)
		return i.client.Update(ctx, node)
	})
}

func (i *Instance) record(profile Profile, trigger string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.actions = append(i.actions, Action{Profile: profile, Trigger: trigger})
}

func (i *Instance) Actions() []Action {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]Action(nil), i.actions...)
}

func (i *Instance) Reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.actions = nil
}
