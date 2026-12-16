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

// Package setup registers the operator's controllers with a manager.
package setup

import (
	"fmt"
	"time"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/aggregates"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/eviction"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/gardenernodelifecycle"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/hypervisor"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/hypervisormaintenance"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/hypervisortaint"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/nodecertificate"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/offboarding"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/onboarding"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/ready"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/traits"
)

// Options contains the controller settings that vary between deployments.
type Options struct {
	CertificateNamespace             string
	CertificateIssuerName            string
	CertificateInterfaceIncludeRegex string
	CertificateInterfaceExcludeRegex string
	OnboardingTimeout                time.Duration
}

// Controllers sets up all controllers with mgr.
func Controllers(mgr ctrl.Manager, opts Options) error {
	client := mgr.GetClient()
	scheme := mgr.GetScheme()

	if err := (&hypervisor.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", hypervisor.ControllerName, err)
	}

	if err := (&hypervisormaintenance.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", hypervisormaintenance.ControllerName, err)
	}

	if err := (&eviction.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", eviction.ControllerName, err)
	}

	if err := (&offboarding.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", offboarding.ControllerName, err)
	}

	if err := (&onboarding.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", onboarding.ControllerName, err)
	}

	if err := (&nodecertificate.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr, opts.CertificateNamespace, opts.CertificateIssuerName,
		opts.CertificateInterfaceIncludeRegex, opts.CertificateInterfaceExcludeRegex); err != nil {
		return fmt.Errorf("set up %s controller: %w", nodecertificate.ControllerName, err)
	}

	if err := (&gardenernodelifecycle.Controller{
		Client:            client,
		Scheme:            scheme,
		OnboardingTimeout: opts.OnboardingTimeout,
	}).SetupWithManager(mgr, opts.CertificateNamespace); err != nil {
		return fmt.Errorf("set up %s controller: %w", gardenernodelifecycle.ControllerName, err)
	}

	if err := (&traits.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", traits.ControllerName, err)
	}

	if err := (&aggregates.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", aggregates.ControllerName, err)
	}

	if err := (&hypervisortaint.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", hypervisortaint.ControllerName, err)
	}

	if err := (&ready.Controller{
		Client: client,
		Scheme: scheme,
	}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up %s controller: %w", ready.ControllerName, err)
	}

	return nil
}
