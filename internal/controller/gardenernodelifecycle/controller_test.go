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

package gardenernodelifecycle

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	controllerpkg "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller"
)

var _ = Describe("Gardener Maintenance Controller", func() {
	const nodeName = "node-test"
	var (
		controller      *Controller
		name            = types.NamespacedName{Name: nodeName}
		reconcileReq    = ctrl.Request{NamespacedName: name}
		maintenanceName = types.NamespacedName{Name: fmt.Sprintf("maint-%v", nodeName), Namespace: "kube-system"}
	)

	BeforeEach(func(ctx SpecContext) {
		controller = &Controller{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
		}

		By("creating the core resource for the Kind Node")
		node := &corev1.Node{
			Name: nodeName,
		}
		Expect(k8sClient.Create(ctx, node)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			By("Cleanup the specific node")
			Expect(k8sClient.Delete(ctx, node)).To(Succeed())
		})

		By("creating the core resource for the Kind hypervisor")
		hypervisor := &kvmv1.Hypervisor{
			Name: nodeName,
			Spec: kvmv1.HypervisorSpec{
				LifecycleEnabled: true,
			},
		}
		Expect(k8sClient.Create(ctx, hypervisor)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			err := k8sClient.Delete(ctx, hypervisor)
			Expect(k8sclient.IgnoreNotFound(err)).To(Succeed())
		})
	})

	Context("When reconciling a node", func() {
		JustBeforeEach(func(ctx SpecContext) {
			_, err := controller.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())
		})
		It("should create a poddisruptionbudget", func(ctx SpecContext) {
			pdb := &policyv1.PodDisruptionBudget{}
			Expect(k8sClient.Get(ctx, maintenanceName, pdb)).To(Succeed())
			Expect(pdb.Spec.MinAvailable).To(HaveField("IntVal", BeNumerically("==", 1)))
		})

		It("should create a failing deployment to signal onboarding not being completed", func(ctx SpecContext) {
			dep := &appsv1.Deployment{}
			Expect(k8sClient.Get(ctx, maintenanceName, dep)).To(Succeed())
			Expect(dep.Spec.Template.Spec.Containers).To(HaveLen(1))
			Expect(dep.Spec.Template.Spec.Containers[0].StartupProbe.Exec.Command).To(Equal([]string{"/bin/false"}))
		})

		When("the node has been onboarded", func() {
			BeforeEach(func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeOnboarding,
					Status:  metav1.ConditionFalse,
					Reason:  "dontcare",
					Message: "dontcare",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			It("should create a deployment with onboarding completed", func(ctx SpecContext) {
				dep := &appsv1.Deployment{}
				Expect(k8sClient.Get(ctx, maintenanceName, dep)).To(Succeed())
				Expect(dep.Spec.Template.Spec.Containers).To(HaveLen(1))
				Expect(dep.Spec.Template.Spec.Containers[0].StartupProbe.Exec.Command).To(Equal([]string{"/bin/true"}))
			})
		})

		When("the node has been offboarded", func() {
			BeforeEach(func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeOffboarded,
					Status:  metav1.ConditionTrue,
					Reason:  "dontcare",
					Message: "dontcare",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			It("should update the poddisruptionbudget to minAvailable 0", func(ctx SpecContext) {
				pdb := &policyv1.PodDisruptionBudget{}
				Expect(k8sClient.Get(ctx, maintenanceName, pdb)).To(Succeed())
				Expect(pdb.Spec.MinAvailable).To(HaveField("IntVal", BeNumerically("==", int32(0))))
			})
		})

	})

	Context("When hypervisor does not exist", func() {
		It("should succeed without error", func(ctx SpecContext) {
			// Delete the hypervisor - controller should handle this gracefully with IgnoreNotFound
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
			Expect(k8sClient.Delete(ctx, hypervisor)).To(Succeed())

			_, err := controller.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("When lifecycle is not enabled", func() {
		BeforeEach(func(ctx SpecContext) {
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
			hypervisor.Spec.LifecycleEnabled = false
			Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())
		})

		It("should return early without error", func(ctx SpecContext) {
			_, err := controller.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Context("When node is terminating and offboarded", func() {
		BeforeEach(func(ctx SpecContext) {
			// Set node as terminating and add required labels for disableInstanceHA
			node := &corev1.Node{}
			Expect(k8sClient.Get(ctx, name, node)).To(Succeed())
			node.Labels = map[string]string{
				corev1.LabelHostname:          nodeName,
				"topology.kubernetes.io/zone": "test-zone",
			}
			node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{
				Type:   "Terminating",
				Status: corev1.ConditionTrue,
			})
			Expect(k8sClient.Update(ctx, node)).To(Succeed())
			Expect(k8sClient.Status().Update(ctx, node)).To(Succeed())

			// Set hypervisor as onboarded and offboarded
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOnboarding,
				Status:  metav1.ConditionFalse,
				Reason:  "Onboarded",
				Message: "Onboarding completed",
			})
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOffboarded,
				Status:  metav1.ConditionTrue,
				Reason:  "Offboarded",
				Message: "Offboarding successful",
			})
			Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
		})

		It("should allow pod eviction by setting the PDB to minAvailable 0", func(ctx SpecContext) {
			_, err := controller.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			pdb := &policyv1.PodDisruptionBudget{}
			Expect(k8sClient.Get(ctx, maintenanceName, pdb)).To(Succeed())
			Expect(pdb.Spec.MinAvailable).To(HaveField("IntVal", BeNumerically("==", int32(0))))
		})
	})

	Context("When the host is offboarded during auto maintenance", func() {
		BeforeEach(func(ctx SpecContext) {
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
			hypervisor.Spec.Maintenance = kvmv1.MaintenanceAuto
			Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOffboarded,
				Status:  metav1.ConditionTrue,
				Reason:  "Offboarded",
				Message: "Offboarding successful",
			})
			Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
		})

		It("should unblock evictions without requiring a HaEnabled condition", func(ctx SpecContext) {
			_, err := controller.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			pdb := &policyv1.PodDisruptionBudget{}
			Expect(k8sClient.Get(ctx, maintenanceName, pdb)).To(Succeed())
			Expect(pdb.Spec.MinAvailable).To(HaveField("IntVal", BeNumerically("==", int32(0))))
		})
	})

	Context("Offboarding taint", func() {
		findOffboardingTaint := func(node *corev1.Node) *corev1.Taint {
			for i := range node.Spec.Taints {
				t := &node.Spec.Taints[i]
				if t.Key == controllerpkg.TaintKeyOffboarding && t.Effect == corev1.TaintEffectNoExecute {
					return t
				}
			}
			return nil
		}

		When("the hypervisor is in maintenance termination and the VMs have been evicted", func() {
			BeforeEach(func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
				hypervisor.Spec.Maintenance = kvmv1.MaintenanceTermination
				Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())

				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeEvicting,
					Status:  metav1.ConditionFalse,
					Reason:  "Succeeded",
					Message: "All VMs evicted",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			It("should add the offboarding NoExecute taint to the node", func(ctx SpecContext) {
				_, err := controller.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				node := &corev1.Node{}
				Expect(k8sClient.Get(ctx, name, node)).To(Succeed())
				taint := findOffboardingTaint(node)
				Expect(taint).NotTo(BeNil())
				Expect(taint.Key).To(Equal(controllerpkg.TaintKeyOffboarding))
				Expect(taint.Effect).To(Equal(corev1.TaintEffectNoExecute))
			})

			It("should be idempotent: a second reconcile must not add a duplicate taint", func(ctx SpecContext) {
				_, err := controller.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				_, err = controller.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				node := &corev1.Node{}
				Expect(k8sClient.Get(ctx, name, node)).To(Succeed())

				count := 0
				for _, t := range node.Spec.Taints {
					if t.Key == controllerpkg.TaintKeyOffboarding {
						count++
					}
				}
				Expect(count).To(Equal(1))
			})
		})

		When("the hypervisor is in auto maintenance and the VMs have been evicted", func() {
			BeforeEach(func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, name, hypervisor)).To(Succeed())
				hypervisor.Spec.Maintenance = kvmv1.MaintenanceAuto
				Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())

				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeEvicting,
					Status:  metav1.ConditionFalse,
					Reason:  "Succeeded",
					Message: "All VMs evicted",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			It("should apply the offboarding NoExecute taint to the node", func(ctx SpecContext) {
				_, err := controller.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				node := &corev1.Node{}
				Expect(k8sClient.Get(ctx, name, node)).To(Succeed())
				Expect(findOffboardingTaint(node)).NotTo(BeNil())
			})
		})

		When("maintenance is unset and the node still carries the offboarding taint", func() {
			BeforeEach(func(ctx SpecContext) {
				node := &corev1.Node{}
				Expect(k8sClient.Get(ctx, name, node)).To(Succeed())
				node.Spec.Taints = append(node.Spec.Taints,
					corev1.Taint{Key: controllerpkg.TaintKeyOffboarding, Effect: corev1.TaintEffectNoExecute},
				)
				Expect(k8sClient.Update(ctx, node)).To(Succeed())
			})

			It("should remove the offboarding taint so the agents can return", func(ctx SpecContext) {
				_, err := controller.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				node := &corev1.Node{}
				Expect(k8sClient.Get(ctx, name, node)).To(Succeed())
				Expect(findOffboardingTaint(node)).To(BeNil())
			})
		})
	})

	Context("Hypervisor watch predicate", func() {
		// Status-only updates keep the generation, so the watch drops them
		// unless this predicate reports a relevant condition change.
		predicateUnderTest := predicate.Predicate(evictingConditionChangedPredicate{})

		makeCondition := func(t string, status metav1.ConditionStatus) metav1.Condition {
			return metav1.Condition{
				Type:    t,
				Status:  status,
				Reason:  "reason",
				Message: "message",
			}
		}

		makeHypervisor := func(conds ...metav1.Condition) *kvmv1.Hypervisor {
			hv := &kvmv1.Hypervisor{
				Name:            "hv-predicate-test",
				ResourceVersion: "1",
				Generation:      1,
				Spec:            kvmv1.HypervisorSpec{LifecycleEnabled: true},
			}
			for _, c := range conds {
				meta.SetStatusCondition(&hv.Status.Conditions, c)
			}
			return hv
		}

		DescribeTable("Update enqueues a reconcile when a condition inspected by Reconcile changes status",
			func(oldConds, newConds []metav1.Condition, want bool) {
				got := predicateUnderTest.Update(event.UpdateEvent{
					ObjectOld: makeHypervisor(oldConds...),
					ObjectNew: makeHypervisor(newConds...),
				})
				Expect(got).To(Equal(want))
			},
			Entry("Evicting appears",
				nil,
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeEvicting, metav1.ConditionTrue)},
				true,
			),
			Entry("Evicting changes (True -> False)",
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeEvicting, metav1.ConditionTrue)},
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeEvicting, metav1.ConditionFalse)},
				true,
			),
			Entry("Offboarded changes (False -> True)",
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeOffboarded, metav1.ConditionFalse)},
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeOffboarded, metav1.ConditionTrue)},
				true,
			),
			Entry("HaEnabled changes (True -> False)",
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeHaEnabled, metav1.ConditionTrue)},
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeHaEnabled, metav1.ConditionFalse)},
				true,
			),
			Entry("Onboarding changes (True -> False)",
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeOnboarding, metav1.ConditionTrue)},
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeOnboarding, metav1.ConditionFalse)},
				true,
			),
			Entry("Evicting is unchanged (True -> True)",
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeEvicting, metav1.ConditionTrue)},
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeEvicting, metav1.ConditionTrue)},
				false,
			),
			Entry("an uninspected condition changes (Ready False -> True)",
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeReady, metav1.ConditionFalse)},
				[]metav1.Condition{makeCondition(kvmv1.ConditionTypeReady, metav1.ConditionTrue)},
				false,
			),
		)
	})

	Context("Onboarding timeout", func() {
		const timeoutNodeName = "node-onboarding-timeout"
		timeoutName := types.NamespacedName{Name: timeoutNodeName}
		timeoutReq := ctrl.Request{NamespacedName: timeoutName}

		BeforeEach(func(ctx SpecContext) {
			controller.OnboardingTimeout = time.Hour

			node := &corev1.Node{Name: timeoutNodeName}
			Expect(k8sClient.Create(ctx, node)).To(Succeed())
			DeferCleanup(func(ctx SpecContext) {
				Expect(k8sclient.IgnoreNotFound(k8sClient.Delete(ctx, node))).To(Succeed())
			})

			hypervisor := &kvmv1.Hypervisor{
				Name: timeoutNodeName,
				Spec: kvmv1.HypervisorSpec{LifecycleEnabled: true},
			}
			Expect(k8sClient.Create(ctx, hypervisor)).To(Succeed())
			DeferCleanup(func(ctx SpecContext) {
				Expect(k8sclient.IgnoreNotFound(k8sClient.Delete(ctx, hypervisor))).To(Succeed())
			})
		})

		It("deletes the node when the onboarding attempt exceeds the timeout", func(ctx SpecContext) {
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, timeoutName, hypervisor)).To(Succeed())
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:               kvmv1.ConditionTypeOnboarding,
				Status:             metav1.ConditionTrue,
				Reason:             kvmv1.ConditionReasonInitial,
				Message:            "Initial onboarding",
				LastTransitionTime: metav1.NewTime(time.Now().Add(-2 * time.Hour)),
			})
			Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())

			_, err := controller.Reconcile(ctx, timeoutReq)
			Expect(err).NotTo(HaveOccurred())

			node := &corev1.Node{}
			err = k8sClient.Get(ctx, timeoutName, node)
			Expect(apierrors.IsNotFound(err)).To(BeTrue(),
				"the stuck node must be deleted so Gardener replaces it")
		})

		It("does not delete the node within the timeout and requeues before it", func(ctx SpecContext) {
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, timeoutName, hypervisor)).To(Succeed())
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:               kvmv1.ConditionTypeOnboarding,
				Status:             metav1.ConditionTrue,
				Reason:             kvmv1.ConditionReasonInitial,
				Message:            "Initial onboarding",
				LastTransitionTime: metav1.NewTime(time.Now().Add(-20 * time.Minute)),
			})
			Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())

			result, err := controller.Reconcile(ctx, timeoutReq)
			Expect(err).NotTo(HaveOccurred())

			node := &corev1.Node{}
			Expect(k8sClient.Get(ctx, timeoutName, node)).To(Succeed())
			Expect(node.DeletionTimestamp.IsZero()).To(BeTrue())
			Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			Expect(result.RequeueAfter).To(BeNumerically("<=", time.Hour))
		})
	})
})
