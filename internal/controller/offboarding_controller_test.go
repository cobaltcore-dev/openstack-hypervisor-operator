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
	"fmt"
	"net/http"
	"os"

	"github.com/gophercloud/gophercloud/v2/testhelper"
	"github.com/gophercloud/gophercloud/v2/testhelper/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

var _ = Describe("Offboarding Controller", func() {
	const (
		EOF            = "EOF"
		serviceId      = "service-1234"
		hypervisorName = "node-test"
		namespaceName  = "namespace-test"
	)

	var (
		offboardingReconciler *HypervisorOffboardingReconciler
		resourceName          = types.NamespacedName{Name: hypervisorName}
		reconcileReq          = ctrl.Request{NamespacedName: resourceName}
		fakeServer            testhelper.FakeServer
	)

	BeforeEach(func(ctx SpecContext) {
		By("Setting up the OpenStack http mock server")
		fakeServer = testhelper.SetupHTTP()
		DeferCleanup(fakeServer.Teardown)

		// Install default handler to fail unhandled requests
		fakeServer.Mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			Fail("Unhandled request to fake server: " + r.Method + " " + r.URL.Path)
		})

		By("Setting KVM_HA_SERVICE_URL environment variable")
		os.Setenv("KVM_HA_SERVICE_URL", fakeServer.Endpoint()+"instance-ha")
		DeferCleanup(func() {
			os.Unsetenv("KVM_HA_SERVICE_URL")
		})

		By("Creating the HypervisorOffboardingReconciler")
		offboardingReconciler = &HypervisorOffboardingReconciler{
			Client:          k8sClient,
			Scheme:          k8sClient.Scheme(),
			computeClient:   client.ServiceClient(fakeServer),
			placementClient: client.ServiceClient(fakeServer),
		}

		By("Creating the namespace for the reconciler")
		ns := &corev1.Namespace{Name: namespaceName}
		Expect(k8sclient.IgnoreAlreadyExists(k8sClient.Create(ctx, ns))).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(k8sClient.Delete(ctx, ns)).To(Succeed())
		})

		By("Creating the hypervisor resource with lifecycle enabled")
		hypervisor := &kvmv1.Hypervisor{
			Name: resourceName.Name,
			Spec: kvmv1.HypervisorSpec{
				LifecycleEnabled: true,
			},
		}
		Expect(k8sClient.Create(ctx, hypervisor)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(k8sClient.Delete(ctx, hypervisor)).To(Succeed())
		})
	})

	Context("Happy Path", func() {
		Context("When marking the hypervisor terminating", func() {
			JustBeforeEach(func(ctx SpecContext) {
				By("Reconciling first to add the finalizer")
				_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				By("Marking the hypervisor for termination")
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				hypervisor.Spec.Maintenance = kvmv1.MaintenanceTermination
				Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())

				By("Setting terminating condition")
				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeOnboarding,
					Status:  metav1.ConditionFalse,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Onboarding completed",
				})
				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeTerminating,
					Status:  metav1.ConditionTrue,
					Reason:  "dontcare",
					Message: "dontcare",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			Context("when the hypervisor was set to ready and has been evicted", func() {
				var getHypervisorsCalled int

				BeforeEach(func(ctx SpecContext) {
					getHypervisorsCalled = 0

					By("Setting hypervisor to ready and evicted")
					hv := &kvmv1.Hypervisor{}
					Expect(k8sClient.Get(ctx, resourceName, hv)).To(Succeed())
					meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
						Type:    kvmv1.ConditionTypeReady,
						Status:  metav1.ConditionTrue,
						Reason:  "dontcare",
						Message: "dontcare",
					})
					meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
						Type:    kvmv1.ConditionTypeEvicting,
						Status:  metav1.ConditionFalse,
						Reason:  "dontcare",
						Message: "dontcare",
					})
					// HypervisorController-side signal that agent pods are gone.
					meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
						Type:    kvmv1.ConditionTypeAgentPodsEvicted,
						Status:  metav1.ConditionTrue,
						Reason:  "NoAgentPods",
						Message: "No agent pods are running on this node",
					})
					Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

					By("Mocking OpenStack API endpoints")
					fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						getHypervisorsCalled++
						Expect(fmt.Fprintf(w, HypervisorWithServers, serviceId, "some reason", hypervisorName)).ToNot(BeNil())
					})

					// c48f6247-abe4-4a24-824e-ea39e108874f comes from the HypervisorWithServers const
					fakeServer.Mux.HandleFunc("GET /resource_providers/c48f6247-abe4-4a24-824e-ea39e108874f", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"uuid": "rp-uuid", "name": "hv-test"}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("GET /resource_providers/rp-uuid/allocations", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"allocations": {}}}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("DELETE /resource_providers/rp-uuid", func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusAccepted)
					})

					fakeServer.Mux.HandleFunc("DELETE /os-services/service-1234", func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusNoContent)
					})
				})

				It("should set the hypervisor offboarding condition", func(ctx SpecContext) {
					_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).NotTo(HaveOccurred())

					hypervisor := &kvmv1.Hypervisor{}
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					Expect(hypervisor.Status.Conditions).To(ContainElement(
						SatisfyAll(
							HaveField("Type", kvmv1.ConditionTypeOffboarded),
							HaveField("Status", metav1.ConditionFalse),
							HaveField("Reason", "Offboarding"),
						),
					))
				})

				It("should set the hypervisor offboarded condition", func(ctx SpecContext) {
					for range 3 {
						_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
						Expect(err).NotTo(HaveOccurred())
					}
					Expect(getHypervisorsCalled).To(BeNumerically(">", 0))

					hypervisor := &kvmv1.Hypervisor{}
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					Expect(hypervisor.Status.Conditions).To(ContainElement(
						SatisfyAll(
							HaveField("Type", kvmv1.ConditionTypeOffboarded),
							HaveField("Status", metav1.ConditionTrue),
							HaveField("Reason", "Offboarded"),
							HaveField("Message", "Offboarding successful"),
						),
					))
				})

				It("should clear Status.Aggregates when removing from all aggregates", func(ctx SpecContext) {
					By("Setting initial aggregates and IDs in status")
					hypervisor := &kvmv1.Hypervisor{}
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					hypervisor.Status.Aggregates = []kvmv1.Aggregate{
						{Name: "zone-a", UUID: "uuid-zone-a"},
						{Name: "test-aggregate", UUID: "uuid-test"},
					}
					hypervisor.Status.ServiceID = serviceId
					hypervisor.Status.HypervisorID = "c48f6247-abe4-4a24-824e-ea39e108874f"
					Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())

					By("Reconciling - offboarding controller will wait for aggregates to be cleared")
					_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).NotTo(HaveOccurred())

					By("Simulating aggregates controller clearing aggregates")
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					hypervisor.Status.Aggregates = []kvmv1.Aggregate{}
					Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())

					By("Reconciling again after aggregates are cleared")
					for range 3 {
						_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
						Expect(err).NotTo(HaveOccurred())
					}

					By("Verifying Status.Aggregates is empty")
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					Expect(hypervisor.Status.Aggregates).To(BeEmpty(), "Status.Aggregates should be cleared after offboarding")
				})
			})
		})
	})

	Context("Auto maintenance", func() {
		var serviceDeletes, resourceProviderDeletes int

		BeforeEach(func(ctx SpecContext) {
			serviceDeletes, resourceProviderDeletes = 0, 0

			By("Setting the hypervisor to auto maintenance with an evicted host")
			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, resourceName, hv)).To(Succeed())
			hv.Spec.Maintenance = kvmv1.MaintenanceAuto
			Expect(k8sClient.Update(ctx, hv)).To(Succeed())
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOnboarding,
				Status:  metav1.ConditionFalse,
				Reason:  kvmv1.ConditionReasonSucceeded,
				Message: "Onboarding completed",
			})
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeEvicting,
				Status:  metav1.ConditionFalse,
				Reason:  "dontcare",
				Message: "dontcare",
			})
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeAgentPodsEvicted,
				Status:  metav1.ConditionTrue,
				Reason:  "NoAgentPods",
				Message: "No agent pods are running on this node",
			})
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			By("Mocking OpenStack API endpoints")
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				Expect(fmt.Fprintf(w, HypervisorWithServers, serviceId, "some reason", hypervisorName)).ToNot(BeNil())
			})
			fakeServer.Mux.HandleFunc("GET /resource_providers/c48f6247-abe4-4a24-824e-ea39e108874f", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"uuid": "rp-uuid", "name": "hv-test"}`)
				Expect(err).NotTo(HaveOccurred())
			})
			fakeServer.Mux.HandleFunc("GET /resource_providers/rp-uuid/allocations", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"allocations": {}}}`)
				Expect(err).NotTo(HaveOccurred())
			})
			fakeServer.Mux.HandleFunc("DELETE /resource_providers/rp-uuid", func(w http.ResponseWriter, r *http.Request) {
				resourceProviderDeletes++
				w.WriteHeader(http.StatusAccepted)
			})
			fakeServer.Mux.HandleFunc("DELETE /os-services/service-1234", func(w http.ResponseWriter, r *http.Request) {
				serviceDeletes++
				w.WriteHeader(http.StatusNoContent)
			})
		})

		It("should offboard the host like termination", func(ctx SpecContext) {
			for range 3 {
				_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
			}
			Expect(serviceDeletes).To(Equal(1))
			Expect(resourceProviderDeletes).To(Equal(1))

			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, resourceName, hv)).To(Succeed())
			offboarded := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded)
			Expect(offboarded).NotTo(BeNil())
			Expect(offboarded.Status).To(Equal(metav1.ConditionTrue))
			Expect(offboarded.Reason).To(Equal("Offboarded"))
		})

		It("should prune the Offboarded condition once maintenance is unset", func(ctx SpecContext) {
			for range 3 {
				_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
			}
			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, resourceName, hv)).To(Succeed())
			Expect(meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded)).To(BeTrue())

			By("Unsetting maintenance")
			hv.Spec.Maintenance = kvmv1.MaintenanceUnset
			Expect(k8sClient.Update(ctx, hv)).To(Succeed())

			_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, resourceName, hv)).To(Succeed())
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded)).To(BeNil())
		})
	})

	Context("Guard Conditions", func() {
		JustBeforeEach(func(ctx SpecContext) {
			result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal(ctrl.Result{}))
		})

		Context("When lifecycle is not enabled, but maintenance is set to termination", func() {
			BeforeEach(func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				hypervisor.Spec.Maintenance = kvmv1.MaintenanceTermination
				hypervisor.Spec.LifecycleEnabled = false
				Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())
			})

			It("should not reconcile", func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				Expect(hypervisor.Status.Conditions).To(BeEmpty())
			})
		})

		Context("When maintenance is not set to termination", func() {
			BeforeEach(func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				hypervisor.Spec.Maintenance = kvmv1.MaintenanceManual
				hypervisor.Spec.MaintenanceReason = "Test maintenance reason"
				Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())
			})

			It("should not reconcile", func(ctx SpecContext) {
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				Expect(hypervisor.Status.Conditions).To(BeEmpty())
			})
		})
	})

	Context("Failure Modes", func() {
		var sharedOffboardingErrorCheck = func(ctx SpecContext, expectedMessageSubstring string) {
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
			Expect(hypervisor.Status.Conditions).To(ContainElement(
				SatisfyAll(
					HaveField("Type", kvmv1.ConditionTypeOffboarded),
					HaveField("Status", metav1.ConditionFalse),
					HaveField("Reason", "Offboarding"),
					HaveField("Message", ContainSubstring(expectedMessageSubstring)),
				),
			))
		}

		BeforeEach(func(ctx SpecContext) {
			By("Setting hypervisor to maintenance termination mode")
			hypervisor := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
			hypervisor.Spec.Maintenance = kvmv1.MaintenanceTermination
			Expect(k8sClient.Update(ctx, hypervisor)).To(Succeed())

			By("Setting initial offboarding condition")
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOffboarded,
				Status:  metav1.ConditionFalse,
				Reason:  "Offboarding",
				Message: "Hypervisor is being offboarded, removing host from nova",
			})
			// Bypass the pod-eviction gate; it is exercised by its own
			// case below.
			meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeAgentPodsEvicted,
				Status:  metav1.ConditionTrue,
				Reason:  "NoAgentPods",
				Message: "No agent pods are running on this node",
			})
			Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
		})

		Context("When getting hypervisor by name fails", func() {
			BeforeEach(func() {
				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"error": "Internal Server Error"}`)
				})
			})

			It("should set offboarding condition with error", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).To(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "")
			})
		})

		Context("When hypervisor still has running VMs", func() {
			BeforeEach(func() {
				hvResponse := `{
					"hypervisors": [{
						"id": "c48f6247-abe4-4a24-824e-ea39e108874f",
						"hypervisor_hostname": "node-test",
						"hypervisor_version": 2002000,
						"state": "up",
						"status": "enabled",
						"running_vms": 2,
						"service": {
							"id": "service-1234",
							"host": "node-test",
							"disabled_reason": ""
						}
					}]
				}`

				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, hvResponse)
				})
			})

			It("should set offboarding condition about running VMs", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "still has 2 running VMs")
			})
		})

		Context("When aggregates are not empty", func() {
			BeforeEach(func(ctx SpecContext) {
				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, `{
						"hypervisors": [{
							"id": "c48f6247-abe4-4a24-824e-ea39e108874f",
							"hypervisor_hostname": "node-test",
							"hypervisor_version": 2002000,
							"state": "up",
							"status": "enabled",
							"running_vms": 0,
							"service": {
								"id": "service-1234",
								"host": "node-test"
							}
						}]
					}`)
				})

				// Simulate aggregates controller hasn't cleared aggregates yet
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				hypervisor.Status.Aggregates = []kvmv1.Aggregate{
					{Name: "zone-a", UUID: "uuid-zone-a"},
					{Name: "test-aggregate", UUID: "uuid-test"},
				}
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			It("should wait for aggregates to be cleared", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				// Aggregates are cleared by the aggregates controller, whose changes
				// are Kubernetes-watched, so no polling requeue is required.
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "Waiting for aggregates to be removed")
			})
		})

		Context("When agent pods are still running on the node", func() {
			var getHypervisorsCalled int

			BeforeEach(func(ctx SpecContext) {
				getHypervisorsCalled = 0
				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					getHypervisorsCalled++
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, `{
						"hypervisors": [{
							"id": "c48f6247-abe4-4a24-824e-ea39e108874f",
							"hypervisor_hostname": "node-test",
							"hypervisor_version": 2002000,
							"state": "up",
							"status": "enabled",
							"running_vms": 0,
							"service": {
								"id": "service-1234",
								"host": "node-test"
							}
						}]
					}`)
				})

				By("Overriding AgentPodsEvicted to False")
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeAgentPodsEvicted,
					Status:  metav1.ConditionFalse,
					Reason:  "AgentPodsRunning",
					Message: "1 agent pod(s) still running on node: monsoon3/nova-compute-xyz",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			It("should wait for the agent pods to be evicted and not delete the compute service", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				// Eviction progress is Kubernetes-watched via the AgentPodsEvicted
				// condition, so no polling requeue is required.
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "Waiting for agent pods to be evicted")
				Expect(getHypervisorsCalled).To(Equal(0),
					"external hypervisor lookup must be short-circuited by the AgentPodsEvicted gate")
			})
		})

		Context("When deleting service fails", func() {
			BeforeEach(func() {
				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, `{
						"hypervisors": [{
							"id": "c48f6247-abe4-4a24-824e-ea39e108874f",
							"hypervisor_hostname": "node-test",
							"hypervisor_version": 2002000,
							"state": "up",
							"status": "enabled",
							"running_vms": 0,
							"service": {
								"id": "service-1234",
								"host": "node-test"
							}
						}]
					}`)
				})

				fakeServer.Mux.HandleFunc("DELETE /os-services/service-1234", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"error": "Internal Server Error"}`)
				})
			})

			It("should set offboarding condition with error", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).To(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "cannot delete service")
			})
		})

		Context("When getting resource provider fails", func() {
			BeforeEach(func() {
				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, `{
						"hypervisors": [{
							"id": "c48f6247-abe4-4a24-824e-ea39e108874f",
							"hypervisor_hostname": "node-test",
							"hypervisor_version": 2002000,
							"state": "up",
							"status": "enabled",
							"running_vms": 0,
							"service": {
								"id": "service-1234",
								"host": "node-test"
							}
						}]
					}`)
				})

				fakeServer.Mux.HandleFunc("DELETE /os-services/service-1234", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				})

				fakeServer.Mux.HandleFunc("GET /resource_providers/c48f6247-abe4-4a24-824e-ea39e108874f", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"error": "Internal Server Error"}`)
				})
			})

			It("should set offboarding condition with error", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).To(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "cannot get resource provider")
			})
		})

		Context("When cleaning up resource provider fails", func() {
			BeforeEach(func() {
				fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, `{
						"hypervisors": [{
							"id": "c48f6247-abe4-4a24-824e-ea39e108874f",
							"hypervisor_hostname": "node-test",
							"hypervisor_version": 2002000,
							"state": "up",
							"status": "enabled",
							"running_vms": 0,
							"service": {
								"id": "service-1234",
								"host": "node-test"
							}
						}]
					}`)
				})

				fakeServer.Mux.HandleFunc("DELETE /os-services/service-1234", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				})

				fakeServer.Mux.HandleFunc("GET /resource_providers/c48f6247-abe4-4a24-824e-ea39e108874f", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, `{"uuid": "rp-uuid", "name": "hv-test"}`)
				})

				fakeServer.Mux.HandleFunc("GET /resource_providers/rp-uuid/allocations", func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, `{"allocations": {}}`)
				})

				fakeServer.Mux.HandleFunc("DELETE /resource_providers/rp-uuid", func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"error": "Internal Server Error"}`)
				})
			})

			It("should set offboarding condition with error", func(ctx SpecContext) {
				result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).To(HaveOccurred())
				Expect(result).To(Equal(ctrl.Result{}))
				sharedOffboardingErrorCheck(ctx, "cannot clean up resource provider")
			})
		})

		Context("When the compute service was already deleted in a previous reconcile", func() {
			// hypervisorID matches the ID in the HypervisorWithServers const
			const hypervisorID = "c48f6247-abe4-4a24-824e-ea39e108874f"

			BeforeEach(func(ctx SpecContext) {
				By("Setting the IDs stored by a previous reconcile")
				hypervisor := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
				hypervisor.Status.ServiceID = serviceId
				hypervisor.Status.HypervisorID = hypervisorID
				meta.SetStatusCondition(&hypervisor.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeEvicting,
					Status:  metav1.ConditionFalse,
					Reason:  "dontcare",
					Message: "dontcare",
				})
				Expect(k8sClient.Status().Update(ctx, hypervisor)).To(Succeed())
			})

			Context("When the resource provider delete fails once and then succeeds", func() {
				var (
					listHypervisorsCalls int
					deleteRPCalled       int
				)

				BeforeEach(func() {
					listHypervisorsCalls = 0
					deleteRPCalled = 0

					// First list call returns the hypervisor, later ones an
					// empty list, as Nova does after the service was deleted.
					fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
						listHypervisorsCalls++
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						if listHypervisorsCalls == 1 {
							_, err := fmt.Fprintf(w, HypervisorWithServers, serviceId, "", hypervisorName)
							Expect(err).NotTo(HaveOccurred())
						} else {
							_, err := fmt.Fprint(w, `{"hypervisors": []}`)
							Expect(err).NotTo(HaveOccurred())
						}
					})

					fakeServer.Mux.HandleFunc("GET /resource_providers/"+hypervisorID, func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"uuid": "rp-uuid", "name": "hv-test"}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("GET /resource_providers/rp-uuid/allocations", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"allocations": {}}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("DELETE /resource_providers/rp-uuid", func(w http.ResponseWriter, r *http.Request) {
						deleteRPCalled++
						if deleteRPCalled == 1 {
							w.WriteHeader(http.StatusInternalServerError)
							_, err := fmt.Fprint(w, `{"error": "Internal Server Error"}`)
							Expect(err).NotTo(HaveOccurred())
						} else {
							w.WriteHeader(http.StatusAccepted)
						}
					})

					fakeServer.Mux.HandleFunc("DELETE /os-services/"+serviceId, func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusNoContent)
					})
				})

				It("should clean up the resource provider and only then mark the hypervisor offboarded", func(ctx SpecContext) {
					By("Reconciling while the hypervisor still exists")
					result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).To(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					sharedOffboardingErrorCheck(ctx, "cannot clean up resource provider")
					Expect(deleteRPCalled).To(Equal(1))

					By("Reconciling after the compute service was deleted")
					result, err = offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					// The hypervisor no longer exists in Nova, but the resource
					// provider must still be deleted before offboarding is done.
					Expect(deleteRPCalled).To(Equal(2))

					hypervisor := &kvmv1.Hypervisor{}
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					Expect(hypervisor.Status.Conditions).To(ContainElement(
						SatisfyAll(
							HaveField("Type", kvmv1.ConditionTypeOffboarded),
							HaveField("Status", metav1.ConditionTrue),
							HaveField("Reason", "Offboarded"),
							HaveField("Message", "Offboarding successful"),
						),
					))
				})
			})

			Context("When the resource provider delete keeps failing", func() {
				var deleteRPCalled int

				BeforeEach(func() {
					deleteRPCalled = 0

					fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"hypervisors": []}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("GET /resource_providers/"+hypervisorID, func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"uuid": "rp-uuid", "name": "hv-test"}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("GET /resource_providers/rp-uuid/allocations", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"allocations": {}}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("DELETE /resource_providers/rp-uuid", func(w http.ResponseWriter, r *http.Request) {
						deleteRPCalled++
						w.WriteHeader(http.StatusInternalServerError)
						_, err := fmt.Fprint(w, `{"error": "Internal Server Error"}`)
						Expect(err).NotTo(HaveOccurred())
					})
				})

				It("should return an error and not mark the hypervisor offboarded", func(ctx SpecContext) {
					_, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).To(HaveOccurred())

					By("Reconciling again while the resource provider delete still fails")
					result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).To(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					sharedOffboardingErrorCheck(ctx, "cannot clean up resource provider")
					Expect(deleteRPCalled).To(Equal(2))
				})
			})

			Context("When the resource provider is already gone", func() {
				var deleteRPCalled int

				BeforeEach(func() {
					deleteRPCalled = 0

					fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Add("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, err := fmt.Fprint(w, `{"hypervisors": []}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("GET /resource_providers/"+hypervisorID, func(w http.ResponseWriter, r *http.Request) {
						w.WriteHeader(http.StatusNotFound)
						_, err := fmt.Fprint(w, `{"error": "Not Found"}`)
						Expect(err).NotTo(HaveOccurred())
					})

					fakeServer.Mux.HandleFunc("DELETE /resource_providers/rp-uuid", func(w http.ResponseWriter, r *http.Request) {
						deleteRPCalled++
						w.WriteHeader(http.StatusAccepted)
					})
				})

				It("should mark the hypervisor offboarded without deleting anything", func(ctx SpecContext) {
					result, err := offboardingReconciler.Reconcile(ctx, reconcileReq)
					Expect(err).NotTo(HaveOccurred())
					Expect(result).To(Equal(ctrl.Result{}))
					Expect(deleteRPCalled).To(BeZero())

					hypervisor := &kvmv1.Hypervisor{}
					Expect(k8sClient.Get(ctx, resourceName, hypervisor)).To(Succeed())
					Expect(hypervisor.Status.Conditions).To(ContainElement(
						SatisfyAll(
							HaveField("Type", kvmv1.ConditionTypeOffboarded),
							HaveField("Status", metav1.ConditionTrue),
							HaveField("Reason", "Offboarded"),
						),
					))
				})
			})
		})
	})
})
