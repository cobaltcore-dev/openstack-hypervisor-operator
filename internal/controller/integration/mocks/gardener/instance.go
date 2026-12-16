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

// Package gardener provides a mock Gardener controller. It reconciles Node
// lifecycle intents recorded by the test.
package gardener

import (
	"context"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

type nodeIntent struct {
	labels      map[string]string
	annotations map[string]string
	terminating bool
	deleted     bool
}

type Instance struct {
	client client.Client
	events chan event.GenericEvent

	mu      sync.Mutex
	intents map[string]*nodeIntent
}

func New(c client.Client) *Instance {
	return &Instance{
		client:  c,
		events:  make(chan event.GenericEvent, 128),
		intents: map[string]*nodeIntent{},
	}
}

func (i *Instance) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("mock-gardener").
		WatchesRawSource(source.Channel(i.events, &handler.EnqueueRequestForObject{})).
		Complete(i)
}

func (i *Instance) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	i.mu.Lock()
	intent, ok := i.intents[req.Name]
	if !ok {
		i.mu.Unlock()
		return ctrl.Result{}, nil
	}
	intentCopy := *intent
	i.mu.Unlock()

	node := &corev1.Node{}
	err := i.client.Get(ctx, types.NamespacedName{Name: req.Name}, node)
	if intentCopy.deleted {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		if err != nil {
			return ctrl.Result{}, err
		}
		if err := i.client.Delete(ctx, node); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		return ctrl.Result{}, nil
	}

	if apierrors.IsNotFound(err) {
		node = &corev1.Node{
			Name:        req.Name,
			Labels:      intentCopy.labels,
			Annotations: intentCopy.annotations,
		}
		if err := i.client.Create(ctx, node); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	if !intentCopy.terminating {
		return ctrl.Result{}, nil
	}
	for _, condition := range node.Status.Conditions {
		if condition.Type == "Terminating" && condition.Status == corev1.ConditionTrue {
			return ctrl.Result{}, nil
		}
	}
	node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{
		Type:    "Terminating",
		Status:  corev1.ConditionTrue,
		Reason:  "ScaleDown",
		Message: "Node is terminating",
	})
	return ctrl.Result{}, i.client.Status().Update(ctx, node)
}

func (i *Instance) CreateNode(ctx context.Context, name string, labels, annotations map[string]string) error {
	i.mu.Lock()
	intent := i.intents[name]
	if intent == nil {
		intent = &nodeIntent{}
		i.intents[name] = intent
	}
	intent.labels = labels
	intent.annotations = annotations
	intent.deleted = false
	i.mu.Unlock()

	return i.enqueue(name)
}

func (i *Instance) MarkTerminating(ctx context.Context, name string) error {
	i.mu.Lock()
	intent := i.intents[name]
	if intent == nil {
		intent = &nodeIntent{}
		i.intents[name] = intent
	}
	intent.terminating = true
	i.mu.Unlock()

	return i.enqueue(name)
}

func (i *Instance) DeleteNode(ctx context.Context, name string) error {
	i.mu.Lock()
	intent := i.intents[name]
	if intent == nil {
		intent = &nodeIntent{}
		i.intents[name] = intent
	}
	intent.deleted = true
	i.mu.Unlock()

	return i.enqueue(name)
}

func (i *Instance) enqueue(name string) error {
	node := &corev1.Node{}
	node.Name = name
	i.events <- event.GenericEvent{Object: node}
	return nil
}

func (i *Instance) Reset() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.intents = map[string]*nodeIntent{}
}
