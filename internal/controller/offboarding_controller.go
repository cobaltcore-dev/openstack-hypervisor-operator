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

package controller

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/services"
	"github.com/gophercloud/gophercloud/v2/openstack/placement/v1/resourceproviders"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sacmetav1 "k8s.io/client-go/applyconfigurations/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
	logger "sigs.k8s.io/controller-runtime/pkg/log"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	apiv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/applyconfigurations/api/v1"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/openstack"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/utils"
)

const (
	OffboardingControllerName = "offboarding"
)

type HypervisorOffboardingReconciler struct {
	k8sclient.Client
	Scheme          *runtime.Scheme
	computeClient   *gophercloud.ServiceClient
	placementClient *gophercloud.ServiceClient
}

// The counter-side in gardener is here:
// https://github.com/gardener/machine-controller-manager/blob/rel-v0.56/pkg/util/provider/machinecontroller/machine.go#L646

// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=hypervisors,verbs=get;list;watch
// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=hypervisors/status,verbs=get;list;watch;update;patch
func (r *HypervisorOffboardingReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	hostname := req.Name
	log := logger.FromContext(ctx).WithName(req.Name).WithValues("hostname", hostname)
	ctx = logger.IntoContext(ctx, log)

	hv := &kvmv1.Hypervisor{}
	if err := r.Get(ctx, k8sclient.ObjectKey{Name: hostname}, hv); err != nil {
		// ignore not found errors, could be deleted
		return ctrl.Result{}, k8sclient.IgnoreNotFound(err)
	}

	if !hv.Spec.LifecycleEnabled {
		return ctrl.Result{}, nil
	}

	if hv.Spec.Maintenance != kvmv1.MaintenanceTermination && hv.Spec.Maintenance != kvmv1.MaintenanceAuto {
		// Drop the Offboarded condition this controller owns so a host that
		// left offboarding does not look gone.
		if meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded) == nil {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, r.Status().Apply(ctx,
			apiv1.Hypervisor(hv.Name).WithStatus(apiv1.HypervisorStatus()),
			k8sclient.ForceOwnership, k8sclient.FieldOwner(OffboardingControllerName))
	}

	// Check if offboarding has already started or completed
	offboardedCondition := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded)
	if offboardedCondition == nil {
		// Start offboarding
		return ctrl.Result{}, r.setOffboardingCondition(ctx, hv, "Hypervisor is being offboarded, removing host from nova")
	}

	if offboardedCondition.Status == metav1.ConditionTrue {
		return ctrl.Result{}, nil
	}

	// Onboarding-condition needs to be either unset or set to false, so that we can continue
	// The first means, onboarding has never started, the second means it has been aborted or finished
	if meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding) {
		return ctrl.Result{}, nil
	}

	// If the service id is set, there might be VMs either from onboarding or even from normal operation
	// In that case we need to wait until those are evicted
	if hv.Status.ServiceID != "" && !meta.IsStatusConditionFalse(hv.Status.Conditions, kvmv1.ConditionTypeEvicting) {
		// Either has not evicted yet, or is still evicting VMs, so we have to wait for that to finish
		return ctrl.Result{}, nil
	}

	// A still-running nova-compute agent would re-register the service we
	// are about to delete, undoing the offboarding. This gate must be checked
	// before any external OpenStack call so that ErrNoHypervisor cannot mark
	// offboarding complete while agent pods are still running on the node.
	if !meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeAgentPodsEvicted) {
		msg := "Waiting for agent pods (nova-compute, neutron) to be evicted from node"
		if cond := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeAgentPodsEvicted); cond != nil && cond.Message != "" {
			msg = "Waiting for agent pods to be evicted: " + cond.Message
		}
		return ctrl.Result{}, r.setOffboardingCondition(ctx, hv, msg)
	}

	hypervisor, err := openstack.GetHypervisorByName(ctx, r.computeClient, hostname, true)
	if err != nil {
		if errors.Is(err, openstack.ErrNoHypervisor) {
			// Deleting the compute service also removed its hypervisor record,
			// so only the resource provider may remain to be cleaned up.
			if err := r.cleanupResourceProvider(ctx, hv.Status.HypervisorID); err != nil {
				return ctrl.Result{}, errors.Join(err, r.setOffboardingCondition(ctx, hv, err.Error()))
			}
			return ctrl.Result{}, r.markOffboarded(ctx, hv)
		}
		return ctrl.Result{}, errors.Join(err, r.setOffboardingCondition(ctx, hv, fmt.Sprintf("cannot get hypervisor by name %s due to %s", hostname, err)))
	}

	// TODO: remove since RunningVMs is only available until micro-version 2.87, and also is updated asynchronously
	// so it might be not accurate
	if hypervisor.RunningVMs > 0 {
		// Still running VMs, cannot delete the service
		msg := fmt.Sprintf("Hypervisor is being offboarded, but still has %d running VMs", hypervisor.RunningVMs)
		return ctrl.Result{}, r.setOffboardingCondition(ctx, hv, msg)
	}

	if hypervisor.Servers != nil && len(*hypervisor.Servers) > 0 {
		// Still VMs assigned to the host, cannot delete the service
		msg := fmt.Sprintf("Hypervisor is being offboarded, but still has %d assigned VMs, "+
			"check with `openstack server list --all-projects --host %s`", len(*hypervisor.Servers), hostname)
		return ctrl.Result{}, r.setOffboardingCondition(ctx, hv, msg)
	}

	// Wait for aggregates controller to remove from all aggregates
	if len(hv.Status.Aggregates) > 0 {
		aggregateNames := make([]string, len(hv.Status.Aggregates))
		for i, agg := range hv.Status.Aggregates {
			aggregateNames[i] = agg.Name
		}
		msg := fmt.Sprintf("Waiting for aggregates to be removed, current: %v", aggregateNames)
		return ctrl.Result{}, r.setOffboardingCondition(ctx, hv, msg)
	}

	err = services.Delete(ctx, r.computeClient, hypervisor.Service.ID).ExtractErr()
	if err != nil && !gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		msg := fmt.Sprintf("cannot delete service %s due to %v", hypervisor.Service.ID, err)
		return ctrl.Result{}, errors.Join(err, r.setOffboardingCondition(ctx, hv, msg))
	}

	if err := r.cleanupResourceProvider(ctx, hypervisor.ID); err != nil {
		return ctrl.Result{}, errors.Join(err, r.setOffboardingCondition(ctx, hv, err.Error()))
	}

	return ctrl.Result{}, r.markOffboarded(ctx, hv)
}

// cleanupResourceProvider removes the Placement resource provider belonging to
// the given hypervisor. A missing resource provider is not an error.
func (r *HypervisorOffboardingReconciler) cleanupResourceProvider(ctx context.Context, hypervisorID string) error {
	if hypervisorID == "" {
		return nil
	}
	rp, err := resourceproviders.Get(ctx, r.placementClient, hypervisorID).Extract()
	if gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot get resource provider: %w", err)
	}
	if err = openstack.CleanupResourceProvider(ctx, r.placementClient, rp); err != nil {
		return fmt.Errorf("cannot clean up resource provider: %w", err)
	}
	return nil
}

func (r *HypervisorOffboardingReconciler) applyStatus(ctx context.Context, hv *kvmv1.Hypervisor, cond *k8sacmetav1.ConditionApplyConfiguration) error {
	statusCfg := apiv1.HypervisorStatus()
	if c := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded); c != nil {
		statusCfg.WithConditions(utils.ConditionFromStatus(*c))
	}
	utils.SetApplyConfigurationStatusCondition(&statusCfg.Conditions, *cond)
	return r.Status().Apply(ctx,
		apiv1.Hypervisor(hv.Name).WithStatus(statusCfg),
		k8sclient.ForceOwnership, k8sclient.FieldOwner(OffboardingControllerName))
}

func (r *HypervisorOffboardingReconciler) setOffboardingCondition(ctx context.Context, hv *kvmv1.Hypervisor, message string) error {
	err := r.applyStatus(ctx, hv, k8sacmetav1.Condition().
		WithType(kvmv1.ConditionTypeOffboarded).
		WithStatus(metav1.ConditionFalse).
		WithReason("Offboarding").
		WithMessage(message))
	if err != nil {
		return fmt.Errorf("cannot update hypervisor status due to %w", err)
	}
	return nil
}

func (r *HypervisorOffboardingReconciler) markOffboarded(ctx context.Context, hv *kvmv1.Hypervisor) error {
	err := r.applyStatus(ctx, hv, k8sacmetav1.Condition().
		WithType(kvmv1.ConditionTypeOffboarded).
		WithStatus(metav1.ConditionTrue).
		WithReason("Offboarded").
		WithMessage("Offboarding successful"))
	if err != nil {
		return fmt.Errorf("cannot update hypervisor status due to %w", err)
	}
	return nil
}

// registerWithManager registers the controller with the Manager without acquiring OpenStack clients.
// This is useful for testing where clients are injected directly.
func (r *HypervisorOffboardingReconciler) registerWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named(OffboardingControllerName).
		For(&kvmv1.Hypervisor{}).
		Complete(r)
}

// SetupWithManager sets up the controller with the Manager.
func (r *HypervisorOffboardingReconciler) SetupWithManager(mgr ctrl.Manager) error {
	ctx := context.Background()

	var err error
	if r.computeClient, err = openstack.GetServiceClient(ctx, "compute", nil); err != nil {
		return err
	}

	r.computeClient.Microversion = "2.93"

	r.placementClient, err = openstack.GetServiceClient(ctx, "placement", nil)
	if err != nil {
		return err
	}
	r.placementClient.Microversion = "1.39" // yoga, or later

	return r.registerWithManager(mgr)
}
