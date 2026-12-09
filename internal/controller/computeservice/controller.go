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

// This controller is the single writer of the Nova compute service state of a
// Hypervisor. The onboarding controller registers the service and records its
// ID; this controller only enables or disables it afterwards.

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sacmetav1 "k8s.io/client-go/applyconfigurations/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
	logger "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/services"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	apiv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/applyconfigurations/api/v1"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/openstack"
)

const (
	// ControllerName is both the controller name and the SSA field manager.
	ControllerName = "computeservice"

	// conditionReasonEnabling marks the acknowledgement as cleared while the
	// enable request is in flight.
	conditionReasonEnabling = "Enabling"
)

// errServiceNotFound marks the recorded service ID as absent from the Nova
// list, so the caller can tell it apart from other failures.
var errServiceNotFound = errors.New("recorded nova-compute service not found")

type desiredState int

const (
	// stateNoOpinion leaves the Nova compute service state to another owner,
	// currently the HA service.
	stateNoOpinion desiredState = iota
	stateEnabled
	stateDisabled
)

// desiredComputeServiceState derives the Nova compute service state from the
// Hypervisor. It is the single owner of that decision, so it must be total:
// every reachable combination returns one of the three states.
func desiredComputeServiceState(hv *kvmv1.Hypervisor) desiredState {
	switch hv.Spec.Maintenance {
	case kvmv1.MaintenanceHA:
		// The HA service owns the service state, including forced_down.
		return stateNoOpinion
	case kvmv1.MaintenanceAuto, kvmv1.MaintenanceManual, kvmv1.MaintenanceTermination:
		return stateDisabled
	}

	// Only MaintenanceUnset is left; the CRD enum admits no other value. The
	// maintenance controller enables the service while spec.maintenance is
	// unset, and the onboarding controller enables it at completion.
	return stateEnabled
}

type Reconciler struct {
	k8sclient.Client
	Scheme        *runtime.Scheme
	ComputeClient *gophercloud.ServiceClient
}

// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=hypervisors,verbs=get;list;watch
// +kubebuilder:rbac:groups=kvm.cloud.sap,resources=hypervisors/status,verbs=get;update;patch
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	hv := &kvmv1.Hypervisor{}
	if err := r.Get(ctx, req.NamespacedName, hv); err != nil {
		return ctrl.Result{}, k8sclient.IgnoreNotFound(err)
	}

	state := desiredComputeServiceState(hv)
	if state == stateNoOpinion {
		return ctrl.Result{}, nil
	}

	// The offboarding controller deletes the Nova service and only then marks
	// the Hypervisor Offboarded. There is nothing left to control, and querying
	// the deleted service would fail on every reconcile of a terminating host.
	if meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded) {
		return ctrl.Result{}, nil
	}

	// The onboarding controller registers the service and records its ID.
	// Without it there is no service this controller could identify.
	if hv.Status.ServiceID == "" {
		return ctrl.Result{}, nil
	}

	service, err := r.getComputeService(ctx, hv)
	if err != nil {
		reason := kvmv1.ConditionReasonFailed
		if errors.Is(err, errServiceNotFound) {
			reason = kvmv1.ConditionReasonServiceNotFound
		}
		return ctrl.Result{}, r.recordFailure(ctx, hv, reason, err)
	}

	status := services.ServiceStatus(service.Status)
	if status != services.ServiceDisabled && status != services.ServiceEnabled {
		err := fmt.Errorf("unexpected nova-compute service status %q for id %s", service.Status, hv.Status.ServiceID)
		return ctrl.Result{}, r.recordFailure(ctx, hv, kvmv1.ConditionReasonFailed, err)
	}

	if status == services.ServiceDisabled && state == stateEnabled {
		return ctrl.Result{}, r.enableComputeService(ctx, hv)
	}
	if status == services.ServiceEnabled && state == stateDisabled {
		return ctrl.Result{}, r.disableComputeService(ctx, hv)
	}

	// Nova already agrees with the desired state. Only a stale acknowledgement
	// needs repair.
	return ctrl.Result{}, r.setCondition(ctx, hv, acknowledgement(hv, state))
}

// getComputeService returns the single Nova compute service of the Hypervisor
// host that carries the recorded service ID. The host and binary filter comes
// from Nova; the ID check keeps an unrelated record from authorizing a write.
func (r *Reconciler) getComputeService(ctx context.Context, hv *kvmv1.Hypervisor) (*services.Service, error) {
	pages, err := services.List(r.ComputeClient, services.ListOpts{
		Host:   hv.Name,
		Binary: "nova-compute",
	}).AllPages(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list nova-compute services for %s: %w", hv.Name, err)
	}
	all, err := services.ExtractServices(pages)
	if err != nil {
		return nil, fmt.Errorf("failed to extract nova-compute services for %s: %w", hv.Name, err)
	}

	var match *services.Service
	for i := range all {
		service := &all[i]
		if service.ID != hv.Status.ServiceID {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("ambiguous nova-compute service %s on %s", hv.Status.ServiceID, hv.Name)
		}
		match = service
	}
	if match == nil {
		return nil, fmt.Errorf("%w: %s on %s", errServiceNotFound, hv.Status.ServiceID, hv.Name)
	}
	return match, nil
}

// disableComputeService disables the service and acknowledges the disable only
// once Nova confirms the same service identity in the disabled state.
func (r *Reconciler) disableComputeService(ctx context.Context, hv *kvmv1.Hypervisor) error {
	log := logger.FromContext(ctx)
	log.Info("Disabling Nova compute service", "id", hv.Status.ServiceID)

	service, err := services.Update(ctx, r.ComputeClient, hv.Status.ServiceID, services.UpdateOpts{
		Status:         services.ServiceDisabled,
		DisabledReason: "Hypervisor CRD: spec.maintenance=" + hv.Spec.Maintenance,
	}).Extract()
	if err != nil {
		return r.recordFailure(ctx, hv, kvmv1.ConditionReasonFailed,
			fmt.Errorf("failed to disable hypervisor due to %w", err))
	}
	if service == nil || service.ID != hv.Status.ServiceID || service.Status != string(services.ServiceDisabled) {
		return r.recordFailure(ctx, hv, kvmv1.ConditionReasonFailed,
			fmt.Errorf("nova-compute service %s did not confirm disabled state", hv.Status.ServiceID))
	}
	return r.applyCondition(ctx, hv, acknowledgement(hv, stateDisabled))
}

// enableComputeService clears the acknowledgement before the enable request, so
// a crash between the two writes leaves migration blocked, not allowed.
func (r *Reconciler) enableComputeService(ctx context.Context, hv *kvmv1.Hypervisor) error {
	log := logger.FromContext(ctx)

	if err := r.applyCondition(ctx, hv, hypervisorDisabledCondition(hv,
		metav1.ConditionFalse, conditionReasonEnabling, "Enabling the Nova compute service", 0)); err != nil {
		return err
	}

	forcedDown := false
	log.Info("Enabling Nova compute service", "id", hv.Status.ServiceID)
	service, err := services.Update(ctx, r.ComputeClient, hv.Status.ServiceID, openstack.UpdateServiceOpts{
		Status:     services.ServiceEnabled,
		ForcedDown: &forcedDown,
	}).Extract()
	if err != nil {
		return r.recordFailure(ctx, hv, kvmv1.ConditionReasonFailed,
			fmt.Errorf("failed to enable hypervisor due to %w", err))
	}
	if service == nil || service.ID != hv.Status.ServiceID || service.Status != string(services.ServiceEnabled) {
		return r.recordFailure(ctx, hv, kvmv1.ConditionReasonFailed,
			fmt.Errorf("nova-compute service %s did not confirm enabled state", hv.Status.ServiceID))
	}
	return r.applyCondition(ctx, hv, acknowledgement(hv, stateEnabled))
}

// acknowledgement is the HypervisorDisabled condition that matches state. Only
// a disabled acknowledgement carries an observed generation, because only it
// authorizes draining the host.
func acknowledgement(hv *kvmv1.Hypervisor, state desiredState) *k8sacmetav1.ConditionApplyConfiguration {
	if state == stateDisabled {
		return hypervisorDisabledCondition(hv,
			metav1.ConditionTrue, kvmv1.ConditionReasonSucceeded, "Hypervisor is disabled", hv.Generation)
	}
	return hypervisorDisabledCondition(hv,
		metav1.ConditionFalse, kvmv1.ConditionReasonSucceeded, "Hypervisor is enabled", 0)
}

// hypervisorDisabledCondition builds the condition write. It keeps the
// transition time while the status does not change, so repeated applies stay
// idempotent. The CRD requires the field, hence it is always set.
func hypervisorDisabledCondition(
	hv *kvmv1.Hypervisor, status metav1.ConditionStatus,
	reason, message string, generation int64,
) *k8sacmetav1.ConditionApplyConfiguration {

	transitionTime := metav1.Now()
	existing := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeHypervisorDisabled)
	if existing != nil && existing.Status == status {
		transitionTime = existing.LastTransitionTime
	}
	return k8sacmetav1.Condition().
		WithType(kvmv1.ConditionTypeHypervisorDisabled).
		WithStatus(status).
		WithReason(reason).
		WithMessage(message).
		WithObservedGeneration(generation).
		WithLastTransitionTime(transitionTime)
}

// setCondition applies the acknowledgement unless the Hypervisor already
// carries exactly that one.
func (r *Reconciler) setCondition(ctx context.Context, hv *kvmv1.Hypervisor, cond *k8sacmetav1.ConditionApplyConfiguration) error {
	if conditionMatches(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeHypervisorDisabled), cond) {
		return nil
	}
	return r.applyCondition(ctx, hv, cond)
}

func conditionMatches(existing *metav1.Condition, cond *k8sacmetav1.ConditionApplyConfiguration) bool {
	if existing == nil {
		return false
	}
	return existing.Status == *cond.Status &&
		existing.Reason == *cond.Reason &&
		existing.Message == *cond.Message &&
		existing.ObservedGeneration == *cond.ObservedGeneration
}

// applyCondition server-side applies the HypervisorDisabled condition and
// nothing else of the Hypervisor status.
func (r *Reconciler) applyCondition(ctx context.Context, hv *kvmv1.Hypervisor, cond *k8sacmetav1.ConditionApplyConfiguration) error {
	statusCfg := apiv1.HypervisorStatus().WithConditions(cond)
	return r.Status().Apply(ctx,
		apiv1.Hypervisor(hv.Name).WithStatus(statusCfg),
		k8sclient.ForceOwnership, k8sclient.FieldOwner(ControllerName))
}

// recordFailure marks the condition Unknown with reason and returns err, so the
// caller keeps the cause in the reconcile error.
func (r *Reconciler) recordFailure(ctx context.Context, hv *kvmv1.Hypervisor, reason string, err error) error {
	applyErr := r.applyCondition(ctx, hv, hypervisorDisabledCondition(hv,
		metav1.ConditionUnknown, reason, err.Error(), 0))
	return errors.Join(err, applyErr)
}

// SetupWithManager sets up the controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.ComputeClient == nil {
		ctx := context.Background()

		var err error
		if r.ComputeClient, err = openstack.GetServiceClient(ctx, "compute", nil); err != nil {
			return err
		}
	}
	r.ComputeClient.Microversion = "2.90" // Xena (or later)

	return ctrl.NewControllerManagedBy(mgr).
		Named(ControllerName).
		For(&kvmv1.Hypervisor{}).
		Complete(r)
}
