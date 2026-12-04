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

package controller

import (
	"context"
	"fmt"
	"maps"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	apps1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	v1 "k8s.io/client-go/applyconfigurations/meta/v1"
	policyv1ac "k8s.io/client-go/applyconfigurations/policy/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logger "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

type GardenerNodeLifecycleController struct {
	k8sclient.Client
	Scheme    *runtime.Scheme
	namespace string
	NodeLifecycleOptions
}

// NodeLifecycleOptions configures the Gardener node lifecycle controller.
type NodeLifecycleOptions struct {
	// OnboardingTimeout bounds how long an onboarding attempt may stay in
	// progress before the Node is deleted to trigger replacement. Zero
	// disables the timeout.
	OnboardingTimeout time.Duration `koanf:"onboarding_timeout" desc:"Maximum duration an onboarding attempt may stay in progress before the Node is deleted to trigger replacement. 0 disables the timeout."`
}

// DefaultNodeLifecycleOptions returns the node lifecycle controller defaults.
func DefaultNodeLifecycleOptions() NodeLifecycleOptions {
	return NodeLifecycleOptions{OnboardingTimeout: time.Hour}
}

// Validate checks that the onboarding timeout is not negative.
func (o NodeLifecycleOptions) Validate() error {
	if o.OnboardingTimeout < 0 {
		return fmt.Errorf("--onboarding-timeout (ONBOARDING_TIMEOUT) must be >= 0, got %s", o.OnboardingTimeout)
	}

	return nil
}

const (
	labelCriticalComponent    = "node.gardener.cloud/critical-component"
	valueReasonTerminating    = "terminating"
	MaintenanceControllerName = "maintenance"
)

// The counter-side in gardener is here:
// https://github.com/gardener/machine-controller-manager/blob/rel-v0.56/pkg/util/provider/machinecontroller/machine.go#L646

// +kubebuilder:rbac:groups="",resources=nodes,verbs=delete;get;list;watch;patch;update;watch
// +kubebuilder:rbac:groups="apps",resources=deployments,verbs=create;delete;get;list;patch;update;watch
// +kubebuilder:rbac:groups="policy",resources=poddisruptionbudgets,verbs=create;delete;get;list;patch;update;watch

func (r *GardenerNodeLifecycleController) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logger.FromContext(ctx).WithName(req.Name)
	ctx = logger.IntoContext(ctx, log)

	node := &corev1.Node{}
	if err := r.Get(ctx, req.NamespacedName, node); err != nil {
		// ignore not found errors, could be deleted
		return ctrl.Result{}, k8sclient.IgnoreNotFound(err)
	}

	hv := &kvmv1.Hypervisor{}
	if err := r.Get(ctx, k8sclient.ObjectKey{Name: req.Name}, hv); err != nil {
		if k8sclient.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
		// Hypervisor not found, nothing to do
		return ctrl.Result{}, nil
	}

	if !hv.Spec.LifecycleEnabled {
		// Nothing to be done
		return ctrl.Result{}, nil
	}

	// Apply the offboarding taint once VMs are gone; gate on Evicting=False
	// to avoid racing with live-migration. Remove it again once neither
	// termination nor auto maintenance is active.
	if (hv.Spec.Maintenance == kvmv1.MaintenanceTermination ||
		hv.Spec.Maintenance == kvmv1.MaintenanceAuto) &&
		meta.IsStatusConditionFalse(hv.Status.Conditions, kvmv1.ConditionTypeEvicting) {
		patched, err := r.ensureOffboardingTaint(ctx, node)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to ensure offboarding taint: %w", err)
		}
		if patched {
			return ctrl.Result{}, nil
		}
	} else if hv.Spec.Maintenance != kvmv1.MaintenanceTermination &&
		hv.Spec.Maintenance != kvmv1.MaintenanceAuto {
		patched, err := r.removeOffboardingTaint(ctx, node)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("failed to remove offboarding taint: %w", err)
		}
		if patched {
			return ctrl.Result{}, nil
		}
	}

	// We do not care about the particular value, as long as it isn't an error
	var minAvailable int32 = 1

	// Onboarding is not in progress anymore, i.e. the host is onboarded
	onboardingCompleted := meta.IsStatusConditionFalse(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
	// Evicting is not in progress anymore, i.e. the host is empty
	offboarded := meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded)

	if offboarded {
		minAvailable = 0

		// Wait for kvm-ha-service to disable HA:
		// https://github.com/cobaltcore-dev/kvm-ha-service/blob/28e3a129211240a0701ad7d737fc760d3cf1f021/internal/controller/hypervisor/controller.go#L57-L85
		if meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeHaEnabled) {
			return ctrl.Result{}, nil // Will be reconciled again when condition changes
		}
	}

	if err := r.ensureBlockingPodDisruptionBudget(ctx, node, minAvailable); err != nil {
		return ctrl.Result{}, err
	}

	if err := r.ensureSignallingDeployment(ctx, node, minAvailable, onboardingCompleted); err != nil {
		return ctrl.Result{}, err
	}

	if r.OnboardingTimeout > 0 && hv.Spec.Maintenance == kvmv1.MaintenanceUnset {
		if onboarding := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding); onboarding != nil &&
			onboarding.Status == metav1.ConditionTrue && !onboarding.LastTransitionTime.IsZero() {
			elapsed := time.Since(onboarding.LastTransitionTime.Time)
			if elapsed >= r.OnboardingTimeout {
				log.Info("Onboarding timed out; deleting node to trigger replacement",
					"node", node.Name,
					"elapsed", elapsed,
					"timeout", r.OnboardingTimeout)
				return ctrl.Result{}, k8sclient.IgnoreNotFound(r.Delete(ctx, node, &k8sclient.DeleteOptions{
					Preconditions: &metav1.Preconditions{UID: &node.UID},
				}))
			}
			return ctrl.Result{RequeueAfter: r.OnboardingTimeout - elapsed}, nil
		}
	}

	return ctrl.Result{}, nil
}

// ensureOffboardingTaint adds the offboarding NoExecute taint if not already
// present. Returns true when a patch was issued (caller should return early).
func (r *GardenerNodeLifecycleController) ensureOffboardingTaint(ctx context.Context, node *corev1.Node) (bool, error) {
	for _, t := range node.Spec.Taints {
		if t.Key == taintKeyOffboarding && t.Effect == corev1.TaintEffectNoExecute {
			return false, nil
		}
	}

	log := logger.FromContext(ctx)
	log.Info("Adding offboarding taint to node",
		"node", node.Name,
		"taint", taintKeyOffboarding,
		"effect", corev1.TaintEffectNoExecute)

	// StrategicMergeFrom merges taints by key, preserving concurrent additions.
	patch := k8sclient.StrategicMergeFrom(node.DeepCopy())
	node.Spec.Taints = append(node.Spec.Taints, corev1.Taint{
		Key:    taintKeyOffboarding,
		Effect: corev1.TaintEffectNoExecute,
	})
	return true, r.Patch(ctx, node, patch, k8sclient.FieldOwner(MaintenanceControllerName))
}

// removeOffboardingTaint removes the offboarding NoExecute taint once neither
// termination nor auto maintenance is active, so the agents can return.
// Returns true when a patch was issued (caller should return early).
func (r *GardenerNodeLifecycleController) removeOffboardingTaint(ctx context.Context, node *corev1.Node) (bool, error) {
	taints := make([]corev1.Taint, 0, len(node.Spec.Taints))
	for _, taint := range node.Spec.Taints {
		if taint.Key != taintKeyOffboarding || taint.Effect != corev1.TaintEffectNoExecute {
			taints = append(taints, taint)
		}
	}
	if len(taints) == len(node.Spec.Taints) {
		return false, nil
	}

	log := logger.FromContext(ctx)
	log.Info("Removing offboarding taint from node",
		"node", node.Name,
		"taint", taintKeyOffboarding,
		"effect", corev1.TaintEffectNoExecute)

	patch := k8sclient.StrategicMergeFrom(node.DeepCopy())
	node.Spec.Taints = taints
	return true, r.Patch(ctx, node, patch, k8sclient.FieldOwner(MaintenanceControllerName))
}

func (r *GardenerNodeLifecycleController) ensureBlockingPodDisruptionBudget(ctx context.Context, node *corev1.Node, minAvailable int32) error {
	name := nameForNode(node)
	nodeLabels := labelsForNode(node)
	gvk, err := apiutil.GVKForObject(node, r.Scheme)
	if err != nil {
		return err
	}

	podDisruptionBudget := policyv1ac.PodDisruptionBudget(name, MaintenanceNamespace).
		WithLabels(nodeLabels).
		WithOwnerReferences(OwnerReference(node, &gvk)).
		WithSpec(policyv1ac.PodDisruptionBudgetSpec().
			WithMinAvailable(intstr.FromInt32(minAvailable)).
			WithSelector(v1.LabelSelector().WithMatchLabels(nodeLabels)))

	return r.Apply(ctx, podDisruptionBudget, k8sclient.FieldOwner(MaintenanceControllerName))
}

func nameForNode(node *corev1.Node) string {
	return fmt.Sprintf("maint-%v", node.Name)
}

func labelsForNode(node *corev1.Node) map[string]string {
	return map[string]string{
		MaintenanceLabelKey: nameForNode(node),
	}
}

func (r *GardenerNodeLifecycleController) ensureSignallingDeployment(ctx context.Context, node *corev1.Node, scale int32, ready bool) error {
	name := nameForNode(node)
	labels := labelsForNode(node)

	podLabels := maps.Clone(labels)
	podLabels[labelCriticalComponent] = "true"

	var command string
	if ready {
		command = "/bin/true"
	} else {
		command = "/bin/false"
	}

	gvk, err := apiutil.GVKForObject(node, r.Scheme)
	if err != nil {
		return err
	}

	deployment := apps1ac.Deployment(name, MaintenanceNamespace).
		WithOwnerReferences(OwnerReference(node, &gvk)).
		WithLabels(labels).
		WithSpec(apps1ac.DeploymentSpec().
			WithReplicas(scale).
			WithSelector(v1.LabelSelector().
				WithMatchLabels(labels)).
			WithStrategy(apps1ac.DeploymentStrategy().
				WithRollingUpdate(apps1ac.RollingUpdateDeployment().
					WithMaxUnavailable(intstr.FromInt(0)).
					WithMaxSurge(intstr.FromInt(1)))).
			WithTemplate(corev1ac.PodTemplateSpec().
				WithLabels(podLabels).
				WithSpec(corev1ac.PodSpec().
					WithHostNetwork(true).
					WithNodeSelector(map[string]string{
						corev1.LabelHostname: node.Labels[corev1.LabelHostname],
					}).
					WithTerminationGracePeriodSeconds(1).
					WithTolerations(
						corev1ac.Toleration().
							WithEffect(corev1.TaintEffectNoExecute).
							WithOperator(corev1.TolerationOpExists),
						corev1ac.Toleration().
							WithEffect(corev1.TaintEffectNoSchedule).
							WithOperator(corev1.TolerationOpExists),
					).
					WithContainers(
						corev1ac.Container().
							WithName("sleep").
							WithImage("keppel.global.cloud.sap/ccloud-dockerhub-mirror/library/busybox:latest").
							WithCommand("sh", "-c", "trap 'exit 0' TERM; sleep infinity & wait").
							WithStartupProbe(corev1ac.Probe().
								WithExec(corev1ac.ExecAction().WithCommand(command)).
								WithInitialDelaySeconds(0).
								WithPeriodSeconds(1).
								WithFailureThreshold(1).
								WithSuccessThreshold(1))))))

	return r.Apply(ctx, deployment, k8sclient.FieldOwner(MaintenanceControllerName))
}

// SetupWithManager sets up the controller with the Manager.
func (r *GardenerNodeLifecycleController) SetupWithManager(mgr ctrl.Manager, namespace string, options NodeLifecycleOptions) error {
	ctx := context.Background()
	_ = logger.FromContext(ctx)
	r.namespace = namespace
	r.NodeLifecycleOptions = options

	hypervisorToNode := handler.EnqueueRequestForOwner(mgr.GetScheme(), mgr.GetRESTMapper(), &corev1.Node{})

	// Maintenance=termination bumps generation; status condition changes do not.
	hypervisorRelevantChange := predicate.Or(
		predicate.GenerationChangedPredicate{},
		evictingConditionChangedPredicate{},
	)

	return ctrl.NewControllerManagedBy(mgr).
		Named(MaintenanceControllerName).
		For(&corev1.Node{}).
		Watches(&kvmv1.Hypervisor{}, hypervisorToNode,
			builder.WithPredicates(hypervisorRelevantChange),
		).
		Owns(&appsv1.Deployment{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		Complete(r)
}

// reconcileRelevantConditions are the only Hypervisor conditions Reconcile
// reads, so status-only changes on them must trigger a reconcile.
var reconcileRelevantConditions = [...]string{
	kvmv1.ConditionTypeEvicting,
	kvmv1.ConditionTypeOnboarding,
	kvmv1.ConditionTypeOffboarded,
	kvmv1.ConditionTypeHaEnabled,
}

// evictingConditionChangedPredicate complements GenerationChangedPredicate,
// which ignores status-only updates.
type evictingConditionChangedPredicate struct {
	predicate.Funcs
}

func (evictingConditionChangedPredicate) Update(e event.UpdateEvent) bool {
	if e.ObjectOld == nil || e.ObjectNew == nil {
		return false
	}
	oldHv, ok1 := e.ObjectOld.(*kvmv1.Hypervisor)
	newHv, ok2 := e.ObjectNew.(*kvmv1.Hypervisor)
	if !ok1 || !ok2 {
		return false
	}
	for _, conditionType := range reconcileRelevantConditions {
		if conditionStatusChanged(oldHv, newHv, conditionType) {
			return true
		}
	}
	return false
}

// conditionStatusChanged reports whether the condition was added, removed, or
// changed its Status.
func conditionStatusChanged(oldHv, newHv *kvmv1.Hypervisor, conditionType string) bool {
	oldCond := meta.FindStatusCondition(oldHv.Status.Conditions, conditionType)
	newCond := meta.FindStatusCondition(newHv.Status.Conditions, conditionType)
	switch {
	case oldCond == nil && newCond == nil:
		return false
	case oldCond == nil || newCond == nil:
		return true
	default:
		return oldCond.Status != newCond.Status
	}
}
