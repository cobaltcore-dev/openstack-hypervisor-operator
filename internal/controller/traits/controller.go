/*
SPDX-FileCopyrightText: Copyright 2024 SAP SE or an SAP affiliate company and cobaltcore-dev contributors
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

package traits

import (
	"context"
	"errors"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sacmetav1 "k8s.io/client-go/applyconfigurations/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/placement/v1/resourceproviders"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	apiv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/applyconfigurations/api/v1"
	controller "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/openstack"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/utils"
)

const (
	customPrefix   = "CUSTOM_"
	ControllerName = "traits"
)

type Controller struct {
	k8sclient.Client
	Scheme        *runtime.Scheme
	serviceClient *gophercloud.ServiceClient
}

// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=hypervisors,verbs=get;list;watch
// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=hypervisors/status,verbs=get;update;patch

func (tc *Controller) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	hv := &kvmv1.Hypervisor{}
	if err := tc.Get(ctx, req.NamespacedName, hv); err != nil {
		// OnboardingReconciler not found errors, could be deleted
		return ctrl.Result{}, k8sclient.IgnoreNotFound(err)
	}

	// apply traits only when lifecycle management is enabled
	if !hv.Spec.LifecycleEnabled {
		return ctrl.Result{}, nil
	}

	// ensure hypervisorID and serviceID are set; if cleared, prune the traits state
	// this controller owns so Handover re-syncs the new resource provider.
	if hv.Status.HypervisorID == "" || hv.Status.ServiceID == "" {
		if len(hv.Status.Traits) > 0 ||
			meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeTraitsUpdated) != nil {
			err := tc.Status().Apply(ctx,
				apiv1.Hypervisor(hv.Name).WithStatus(apiv1.HypervisorStatus()),
				k8sclient.ForceOwnership, k8sclient.FieldOwner(ControllerName))
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: controller.DefaultPollTime}, nil
	}

	if hv.Spec.Maintenance == kvmv1.MaintenanceTermination ||
		hv.Spec.Maintenance == kvmv1.MaintenanceAuto {
		return ctrl.Result{}, nil
	}

	// Only run when onboarding is complete (False) or in Handover phase
	onboardingCondition := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
	if onboardingCondition == nil {
		// Onboarding hasn't started yet
		return ctrl.Result{}, nil
	}
	if onboardingCondition.Status == metav1.ConditionTrue && onboardingCondition.Reason != kvmv1.ConditionReasonHandover {
		// Onboarding is in progress (Initial/Testing) — not yet at Handover
		return ctrl.Result{}, nil
	}

	statusCustomTraits := customTraitsOf(hv.Status.Traits)

	if slices.Equal(
		slices.Sorted(slices.Values(hv.Spec.CustomTraits)),
		slices.Sorted(slices.Values(statusCustomTraits)),
	) {
		// Nothing to apply; only ensure the success condition is set,
		// since it gates the handover phase.
		if meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeTraitsUpdated) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, tc.applyTraitsStatus(ctx, hv, hv.Status.Traits,
			getTraitCondition(nil, "Traits in sync"))
	}

	// fetch the traits currently set in placement
	current, err := resourceproviders.GetTraits(ctx, tc.serviceClient, hv.Status.HypervisorID).Extract()
	if err != nil {
		return ctrl.Result{}, errors.Join(err,
			tc.applyTraitsStatus(ctx, hv, hv.Status.Traits, getTraitCondition(err, "Failed to get current traits from placement")))
	}

	// the applied set is what placement currently reports
	appliedCustomTraits := customTraitsOf(current.Traits)
	toAdd := utils.Difference(appliedCustomTraits, hv.Spec.CustomTraits)
	toRemove := utils.Difference(hv.Spec.CustomTraits, appliedCustomTraits)

	var targetTraits []string
	slices.Sort(current.Traits)
	for _, trait := range current.Traits {
		if !slices.Contains(toRemove, trait) {
			targetTraits = append(targetTraits, trait)
		}
	}

	for _, traitToAdd := range toAdd {
		// avoid duplicates in case the trait is already present
		if !slices.Contains(targetTraits, traitToAdd) {
			targetTraits = append(targetTraits, traitToAdd)
		}
	}
	slices.Sort(targetTraits)

	if !slices.Equal(current.Traits, targetTraits) {
		result := openstack.UpdateTraits(ctx, tc.serviceClient, hv.Status.HypervisorID, openstack.UpdateTraitsOpts{
			ResourceProviderGeneration: current.ResourceProviderGeneration,
			Traits:                     targetTraits,
		})
		if result.Err != nil {
			return ctrl.Result{}, errors.Join(result.Err,
				tc.applyTraitsStatus(ctx, hv, hv.Status.Traits, getTraitCondition(result.Err, "Failed to update traits in placement")))
		}
	}

	// update status unconditionally, since we want always to propagate the current traits
	return ctrl.Result{}, tc.applyTraitsStatus(ctx, hv, targetTraits, getTraitCondition(nil, "Traits successfully updated"))
}

func (tc *Controller) applyTraitsStatus(ctx context.Context, hv *kvmv1.Hypervisor, traits []string, cond metav1.Condition) error {
	statusCfg := apiv1.HypervisorStatus()
	if c := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeTraitsUpdated); c != nil {
		statusCfg.WithConditions(utils.ConditionFromStatus(*c))
	}
	utils.SetApplyConfigurationStatusCondition(&statusCfg.Conditions,
		*k8sacmetav1.Condition().
			WithType(cond.Type).
			WithStatus(cond.Status).
			WithReason(cond.Reason).
			WithMessage(cond.Message))
	if traits != nil {
		statusCfg.WithTraits(traits...)
	}
	return tc.Status().Apply(ctx,
		apiv1.Hypervisor(hv.Name).WithStatus(statusCfg),
		k8sclient.ForceOwnership, k8sclient.FieldOwner(ControllerName))
}

// getTraitCondition creates a Condition object for trait updates
func getTraitCondition(err error, msg string) metav1.Condition {
	// set status condition
	var (
		reason  = kvmv1.ConditionReasonSucceeded
		message = msg
		status  = metav1.ConditionTrue
	)

	if err != nil {
		status = metav1.ConditionFalse
		reason = kvmv1.ConditionReasonFailed
		if msg != "" {
			message = msg + ": " + err.Error()
		} else {
			message = err.Error()
		}
	}

	return metav1.Condition{
		Type:    kvmv1.ConditionTypeTraitsUpdated,
		Status:  status,
		Reason:  reason,
		Message: message,
	}
}

// customTraitsOf returns the subset of traits carrying the CUSTOM_ prefix.
func customTraitsOf(traits []string) []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, trait := range traits {
			if strings.HasPrefix(trait, customPrefix) && !yield(trait) {
				return
			}
		}
	})
}

// registerWithManager registers the controller with the Manager without acquiring OpenStack clients.
// This is useful for testing where clients are injected directly.
func (tc *Controller) registerWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named(ControllerName).
		For(&kvmv1.Hypervisor{}).
		Complete(tc)
}

// SetupWithManager sets up the controller with the Manager.
func (tc *Controller) SetupWithManager(mgr ctrl.Manager) error {
	ctx := context.Background()

	var err error
	if tc.serviceClient, err = openstack.GetServiceClient(ctx, "placement", nil); err != nil {
		return err
	}
	tc.serviceClient.Microversion = "1.39" // yoga, or later

	return tc.registerWithManager(mgr)
}
