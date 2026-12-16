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

// Package kvmhaservice provides a mock kvm-ha-service controller. Tests
// request HA transitions, and the reconciler applies them to Hypervisors.
package kvmhaservice

import (
	"context"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

type Action struct {
	Enabled bool
	Reason  string
}

type request struct {
	enabled      bool
	reason       string
	message      string
	actionReason string
	done         chan struct{}
}

type Instance struct {
	client client.Client
	events chan event.GenericEvent

	mu      sync.Mutex
	desired map[string]request
	actions []Action
}

func New(c client.Client) *Instance {
	return &Instance{
		client:  c,
		events:  make(chan event.GenericEvent, 128),
		desired: map[string]request{},
	}
}

func (i *Instance) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("mock-kvm-ha-service").
		WatchesRawSource(source.Channel(i.events, &handler.EnqueueRequestForObject{})).
		Complete(i)
}

func (i *Instance) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	i.mu.Lock()
	desired, ok := i.desired[req.Name]
	if ok {
		delete(i.desired, req.Name)
	}
	i.mu.Unlock()
	if !ok {
		return ctrl.Result{}, nil
	}

	status := metav1.ConditionFalse
	if desired.enabled {
		status = metav1.ConditionTrue
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		hv := &kvmv1.Hypervisor{}
		if err := i.client.Get(ctx, types.NamespacedName{Name: req.Name}, hv); err != nil {
			return err
		}
		meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
			Type:    kvmv1.ConditionTypeHaEnabled,
			Status:  status,
			Reason:  desired.reason,
			Message: desired.message,
		})
		return i.client.Status().Update(ctx, hv)
	}); err != nil {
		return ctrl.Result{}, err
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	i.actions = append(i.actions, Action{Enabled: desired.enabled, Reason: desired.actionReason})
	if desired.done != nil {
		close(desired.done)
	}
	return ctrl.Result{}, nil
}

func (i *Instance) Enable(ctx context.Context, name string) error {
	return i.request(ctx, name, request{
		enabled:      true,
		reason:       kvmv1.ConditionReasonSucceeded,
		message:      "HA is enabled",
		actionReason: "Handover",
	})
}

func (i *Instance) Disable(ctx context.Context, name string) error {
	return i.request(ctx, name, request{
		enabled:      false,
		reason:       kvmv1.ConditionReasonHaEvicted,
		message:      "HA disabled due to eviction",
		actionReason: kvmv1.ConditionReasonHaEvicted,
	})
}

func (i *Instance) request(ctx context.Context, name string, desired request) error {
	desired.done = make(chan struct{})
	i.mu.Lock()
	i.desired[name] = desired
	i.mu.Unlock()

	hv := &kvmv1.Hypervisor{}
	hv.Name = name
	i.events <- event.GenericEvent{Object: hv}

	select {
	case <-desired.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (i *Instance) Actions() []Action {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]Action(nil), i.actions...)
}

func (i *Instance) Reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.desired = map[string]request{}
	i.actions = nil
}
