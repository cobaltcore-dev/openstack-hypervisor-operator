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
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2/testhelper"
	"github.com/gophercloud/gophercloud/v2/testhelper/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/clock"
	clocktesting "k8s.io/utils/clock/testing"
	ctrl "sigs.k8s.io/controller-runtime"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

const (
	HypervisorWithServers = `{
    "hypervisors": [
        {
            "service": {
                "host": "e6a37ee802d74863ab8b91ade8f12a67",
                "id": "%s",
                "disabled_reason": "%s"
            },
            "cpu_info": {
                "arch": "x86_64",
                "model": "Nehalem",
                "vendor": "Intel",
                "features": [
                    "pge",
                    "clflush"
                ],
                "topology": {
                    "cores": 1,
                    "threads": 1,
                    "sockets": 4
                }
            },
            "current_workload": 0,
            "status": "enabled",
            "state": "up",
            "disk_available_least": 0,
            "host_ip": "1.1.1.1",
            "free_disk_gb": 1028,
            "free_ram_mb": 7680,
            "hypervisor_hostname": %q,
            "hypervisor_type": "fake",
            "hypervisor_version": 2002000,
            "id": "c48f6247-abe4-4a24-824e-ea39e108874f",
            "local_gb": 1028,
            "local_gb_used": 0,
            "memory_mb": 8192,
            "memory_mb_used": 512,
            "running_vms": 0,
            "vcpus": 1,
            "vcpus_used": 0
        }
    ]
}`
)

// hypervisorRecordJSON builds a GET /os-hypervisors/detail record.
func hypervisorRecordJSON(hypervisorID, serviceID, state, status string) string {
	return fmt.Sprintf(`{"service": {"id": "%s"}, "hypervisor_hostname": %q, "id": "%s", "state": "%s", "status": "%s", "hypervisor_version": 2002000}`,
		serviceID, hypervisorName, hypervisorID, state, status)
}

// hypervisorListJSON wraps records into a GET /os-hypervisors/detail response.
func hypervisorListJSON(records ...string) string {
	return `{"hypervisors": [` + strings.Join(records, ",") + `]}`
}

const hypervisorName = "test-host"

var _ = Describe("Onboarding Controller", func() {
	const (
		region           = "test-region"
		availabilityZone = "test-az"
		serviceId        = "service-id"
		hypervisorId     = "c48f6247-abe4-4a24-824e-ea39e108874f"

		flavorDetailsBody = `{
    "flavors": [
        {
            "OS-FLV-DISABLED:disabled": false,
            "disk": 0,
            "OS-FLV-EXT-DATA:ephemeral": 0,
            "os-flavor-access:is_public": true,
            "id": "1",
            "links": [],
            "name": "c_k_c2_m2_v2",
            "ram": 2048,
            "swap": 0,
            "vcpus": 2,
            "rxtx_factor": 1.0,
            "description": null,
            "extra_specs": {}
        }
	]
}`
		imagesBody = `{
    "images": [
        {
            "status": "active",
            "name": "cirros-kvm",
            "tags": [],
            "container_format": "bare",
            "created_at": "2014-11-07T17:07:06Z",
            "disk_format": "qcow2",
            "updated_at": "2014-11-07T17:19:09Z",
            "visibility": "public",
            "self": "/v2/images/1bea47ed-f6a9-463b-b423-14b9cca9ad27",
            "min_disk": 0,
            "protected": false,
            "id": "1bea47ed-f6a9-463b-b423-14b9cca9ad27",
            "file": "/v2/images/1bea47ed-f6a9-463b-b423-14b9cca9ad27/file",
            "checksum": "64d7c1cd2b6f60c92c14662941cb7913",
            "os_hash_algo": "sha512",
            "os_hash_value": "...",
            "os_hidden": false,
            "owner": "5ef70662f8b34079a6eddb8da9d75fe8",
            "size": 13167616,
            "min_ram": 0,
            "schema": "/v2/schemas/image",
            "virtual_size": null
        }
	]
}`

		networksBody = `{
    "networks": [
        {
            "admin_state_up": true,
            "id": "network-id",
            "name": "net1",
            "provider:network_type": "vlan",
            "provider:physical_network": "physnet1",
            "provider:segmentation_id": 1000,
            "router:external": false,
            "shared": false,
            "status": "ACTIVE",
            "subnets": [],
            "tenant_id": "project-id",
            "project_id": "project-id"
        }
    ]
}`

		emptyServersBody = `{"servers": [], "servers_links": []}`

		// The body actually doesn't return a status, but it simplifies the test
		createServerBody = `{
    "server": {
        "id": "server-id",
		"status": "ACTIVE"
    }
}`
	)

	var (
		onboardingReconciler *OnboardingController
		namespacedName       = types.NamespacedName{Name: hypervisorName}
		fakeServer           testhelper.FakeServer
		reconcileReq         = ctrl.Request{NamespacedName: namespacedName}
		reconcileLoop        = func(ctx SpecContext, steps int) (err error) {
			for range steps {
				_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
				if err != nil {
					return
				}
			}
			return
		}
	)

	BeforeEach(func(ctx SpecContext) {
		By("Setting up the OpenStack http mock server")
		fakeServer = testhelper.SetupHTTP()
		DeferCleanup(fakeServer.Teardown)

		// Install default handler to fail unhandled requests
		fakeServer.Mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			Fail("Unhandled request to fake server: " + r.Method + " " + r.URL.Path)
		})

		os.Setenv("KVM_HA_SERVICE_URL", fakeServer.Endpoint()+"instance-ha")
		DeferCleanup(func() {
			os.Unsetenv("KVM_HA_SERVICE_URL")
		})

		By("creating the resource for the Kind Hypervisor")
		hv := &kvmv1.Hypervisor{
			Name: hypervisorName,
			Labels: map[string]string{
				corev1.LabelTopologyRegion: region,
				corev1.LabelTopologyZone:   availabilityZone,
				corev1.LabelHostname:       hypervisorName,
			},
			Spec: kvmv1.HypervisorSpec{
				LifecycleEnabled: true,
			},
		}
		Expect(k8sClient.Create(ctx, hv)).To(Succeed())
		DeferCleanup(func(ctx SpecContext) {
			Expect(k8sClient.Delete(ctx, hv)).To(Succeed())
		})

		onboardingReconciler = &OnboardingController{
			Client:            k8sClient,
			Scheme:            k8sClient.Scheme(),
			TestFlavorID:      "1",
			Clock:             clock.RealClock{},
			computeClient:     client.ServiceClient(fakeServer),
			testComputeClient: client.ServiceClient(fakeServer),
			testImageClient:   client.ServiceClient(fakeServer),
			testNetworkClient: client.ServiceClient(fakeServer),
			testVolumeClient:  client.ServiceClient(fakeServer),
		}

		DeferCleanup(func() {
			onboardingReconciler = nil
		})
	})

	Context("aborting onboarding", func() {
		DescribeTable("preserves successful onboarding without OpenStack cleanup",
			func(ctx SpecContext, maintenance string, lifecycleEnabled bool) {
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Spec.Maintenance = maintenance
				hv.Spec.LifecycleEnabled = lifecycleEnabled
				Expect(k8sClient.Update(ctx, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:               kvmv1.ConditionTypeOnboarding,
					Status:             metav1.ConditionFalse,
					Reason:             kvmv1.ConditionReasonSucceeded,
					Message:            "Onboarding completed",
					LastTransitionTime: metav1.NewTime(time.Date(2026, time.September, 21, 12, 59, 6, 0, time.UTC)),
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())
				originalStatus := hv.Status.DeepCopy()
				originalResourceVersion := hv.ResourceVersion

				// The default mock handler fails any OpenStack request, including cleanup.
				Expect(reconcileLoop(ctx, 2)).To(Succeed())
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status).To(Equal(*originalStatus))
				Expect(hv.ResourceVersion).To(Equal(originalResourceVersion))
			},
			Entry("when termination begins", kvmv1.MaintenanceTermination, true),
			Entry("when lifecycle management is disabled", kvmv1.MaintenanceUnset, false),
		)

		DescribeTable("cleans up test servers and aborts incomplete onboarding",
			func(ctx SpecContext, reason, maintenance string, lifecycleEnabled bool, message string) {
				listRequests, deleteRequests := 0, 0
				fakeServer.Mux.HandleFunc("GET /servers", func(w http.ResponseWriter, r *http.Request) {
					listRequests++
					Expect(r.URL.Query().Get("name")).To(Equal(testPrefixName + "-" + hypervisorName))
					w.Header().Set("Content-Type", "application/json")
					_, err := fmt.Fprint(w, `{"servers": [{"id": "test-server-id", "name": "ohooc-test-host"}]}`)
					Expect(err).NotTo(HaveOccurred())
				})
				fakeServer.Mux.HandleFunc("DELETE /servers/test-server-id", func(w http.ResponseWriter, _ *http.Request) {
					deleteRequests++
					w.WriteHeader(http.StatusAccepted)
				})

				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Spec.Maintenance = maintenance
				hv.Spec.LifecycleEnabled = lifecycleEnabled
				Expect(k8sClient.Update(ctx, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeOnboarding,
					Status:  metav1.ConditionTrue,
					Reason:  reason,
					Message: "Onboarding in progress",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				Expect(reconcileLoop(ctx, 2)).To(Succeed())
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				condition := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Status).To(Equal(metav1.ConditionFalse))
				Expect(condition.Reason).To(Equal(kvmv1.ConditionReasonAborted))
				Expect(condition.Message).To(Equal(message))
				Expect(listRequests).To(Equal(1))
				Expect(deleteRequests).To(Equal(1))
			},
			Entry("Initial during termination", kvmv1.ConditionReasonInitial, kvmv1.MaintenanceTermination, true, "Aborted due to MaintenanceTermination"),
			Entry("Testing during termination", kvmv1.ConditionReasonTesting, kvmv1.MaintenanceTermination, true, "Aborted due to MaintenanceTermination"),
			Entry("Handover during termination", kvmv1.ConditionReasonHandover, kvmv1.MaintenanceTermination, true, "Aborted due to MaintenanceTermination"),
			Entry("Initial with lifecycle disabled", kvmv1.ConditionReasonInitial, kvmv1.MaintenanceUnset, false, "Aborted due to LifecycleEnabled being false"),
			Entry("Testing with lifecycle disabled", kvmv1.ConditionReasonTesting, kvmv1.MaintenanceUnset, false, "Aborted due to LifecycleEnabled being false"),
			Entry("Handover with lifecycle disabled", kvmv1.ConditionReasonHandover, kvmv1.MaintenanceUnset, false, "Aborted due to LifecycleEnabled being false"),
		)
	})

	Context("initial setup of a new hypervisor", func() {
		var hypervisorListBody, serviceState string

		BeforeEach(func() {
			hypervisorListBody = fmt.Sprintf(HypervisorWithServers, serviceId, "", hypervisorName)
			serviceState = "up"
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, hypervisorListBody)
				Expect(err).NotTo(HaveOccurred())
			})

			fakeServer.Mux.HandleFunc("PUT /os-services/service-id", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprintf(w, `{"service": {"id": "%v", "status": "enabled", "state": %q}}`, serviceId, serviceState)
				Expect(err).NotTo(HaveOccurred())
			})
		})

		When("it is a clean setup", func() {
			It("should set the Service- and HypervisorId from Nova", func(ctx SpecContext) {
				By("Reconciling the created resource")
				err := reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.ServiceID).To(Equal(serviceId))
				Expect(hv.Status.HypervisorID).To(Equal(hypervisorId))
			})

			It("should update the status accordingly", func(ctx SpecContext) {
				By("Reconciling the created resource to set IDs")
				err := reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Simulating aggregates controller setting aggregates")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
					{Name: testAggregateName, UUID: "uuid-" + testAggregateName},
				}
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Reconciling again to process onboarding")
				err = reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.Conditions).To(ContainElement(
					SatisfyAll(
						HaveField("Type", kvmv1.ConditionTypeOnboarding),
						HaveField("Status", metav1.ConditionTrue),
						HaveField("Reason", kvmv1.ConditionReasonTesting),
					),
				))
			})
		})

		When("it the host is already in an unexpected aggregate", func() {
			It("should set the Service- and HypervisorId from Nova", func(ctx SpecContext) {
				By("Reconciling the created resource")
				err := reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.ServiceID).To(Equal(serviceId))
				Expect(hv.Status.HypervisorID).To(Equal(hypervisorId))
			})

			It("should update the status accordingly", func(ctx SpecContext) {
				By("Reconciling the created resource to set IDs")
				err := reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Simulating aggregates controller setting aggregates")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
					{Name: testAggregateName, UUID: "uuid-" + testAggregateName},
				}
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Reconciling again to process onboarding")
				err = reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.Conditions).To(ContainElement(
					SatisfyAll(
						HaveField("Type", kvmv1.ConditionTypeOnboarding),
						HaveField("Status", metav1.ConditionTrue),
						HaveField("Reason", kvmv1.ConditionReasonTesting),
					),
				))
			})
		})

		When("no compute service is up for the hostname yet", func() {
			BeforeEach(func() {
				hypervisorListBody = hypervisorListJSON(hypervisorRecordJSON(hypervisorId, serviceId, "down", "disabled"))
				serviceState = "down"
			})

			It("waits in Initial until the service reports up", func(ctx SpecContext) {
				Expect(reconcileLoop(ctx, 1)).To(Succeed())

				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.ServiceID).To(Equal(serviceId))
				Expect(hv.Status.HypervisorID).To(Equal(hypervisorId))

				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
					{Name: testAggregateName, UUID: "uuid-" + testAggregateName},
				}
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				result, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))

				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				condition := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Reason).To(Equal(kvmv1.ConditionReasonInitial))
				Expect(condition.Message).To(ContainSubstring("nova-compute service to report up"))

				serviceState = "up"
				Expect(reconcileLoop(ctx, 1)).To(Succeed())

				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				condition = meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Reason).To(Equal(kvmv1.ConditionReasonTesting))
			})
		})

		When("the stored compute service vanished", func() {
			var enableOldCalls, enableNewCalls int

			BeforeEach(func(ctx SpecContext) {
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Status.HypervisorID = "hv-old"
				hv.Status.ServiceID = "service-old"
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:   kvmv1.ConditionTypeOnboarding,
					Status: metav1.ConditionTrue,
					Reason: kvmv1.ConditionReasonInitial,
				})
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
					{Name: testAggregateName, UUID: "uuid-" + testAggregateName},
				}
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				hypervisorListBody = hypervisorListJSON(hypervisorRecordJSON("hv-new", "service-new", "up", "disabled"))

				fakeServer.Mux.HandleFunc("PUT /os-services/service-old", func(w http.ResponseWriter, r *http.Request) {
					enableOldCalls++
					w.WriteHeader(http.StatusNotFound)
				})
				fakeServer.Mux.HandleFunc("PUT /os-services/service-new", func(w http.ResponseWriter, r *http.Request) {
					enableNewCalls++
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, err := fmt.Fprint(w, `{"service": {"id": "service-new", "status": "enabled", "state": "up"}}`)
					Expect(err).NotTo(HaveOccurred())
				})
			})

			It("re-resolves the identity and enables the replacement service", func(ctx SpecContext) {
				result, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))

				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.ServiceID).To(BeEmpty())

				// The next reconciles adopt the replacement service and enable it.
				Expect(reconcileLoop(ctx, 2)).To(Succeed())
				Expect(enableOldCalls).To(Equal(1))
				Expect(enableNewCalls).To(Equal(1))
			})
		})
	})

	Context("running tests after initial setup", func() {
		var (
			serverActionHandler func(http.ResponseWriter, *http.Request)
			serverDeleteHandler func(http.ResponseWriter, *http.Request)
			serverDetailHandler func(http.ResponseWriter, *http.Request)
			serverListHandler   func(http.ResponseWriter, *http.Request)
			volumeListHandler   func(http.ResponseWriter, *http.Request)
		)

		BeforeEach(func(ctx SpecContext) {
			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			hv.Status.HypervisorID = hypervisorId
			hv.Status.ServiceID = serviceId
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:   kvmv1.ConditionTypeOnboarding,
				Status: metav1.ConditionTrue,
				Reason: kvmv1.ConditionReasonInitial,
			})
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			fakeServer.Mux.HandleFunc("PUT /os-services/service-id", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprintf(w, `{"service": {"id": "%v", "status": "enabled", "state": "up"}}`, serviceId)
				Expect(err).NotTo(HaveOccurred())
			})

			serverListHandler = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, emptyServersBody)
				Expect(err).NotTo(HaveOccurred())
			}
			fakeServer.Mux.HandleFunc("GET /servers", func(w http.ResponseWriter, r *http.Request) {
				serverListHandler(w, r)
			})

			serverDetailHandler = func(w http.ResponseWriter, _ *http.Request) {
				_, err := fmt.Fprint(w, emptyServersBody)
				Expect(err).NotTo(HaveOccurred())
			}
			fakeServer.Mux.HandleFunc("GET /servers/detail", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				serverDetailHandler(w, r)
			})

			fakeServer.Mux.HandleFunc("POST /instance-ha", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{}`)
				Expect(err).NotTo(HaveOccurred())
			})

			fakeServer.Mux.HandleFunc("GET /images", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, imagesBody)
				Expect(err).NotTo(HaveOccurred())
			})

			fakeServer.Mux.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, networksBody)
				Expect(err).NotTo(HaveOccurred())
			})

			volumeListHandler = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"volumes": []}`)
				Expect(err).NotTo(HaveOccurred())
			}
			fakeServer.Mux.HandleFunc("GET /volumes/detail", func(w http.ResponseWriter, r *http.Request) {
				volumeListHandler(w, r)
			})

			fakeServer.Mux.HandleFunc("POST /servers", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, createServerBody)
				Expect(err).NotTo(HaveOccurred())
			})

			serverActionHandler = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprintf(w, `{"output": "FAKE CONSOLE OUTPUT\nANOTHER\nLAST LINE\nohooc--%v-%v\n"}`, hv.Name, hv.UID)
				Expect(err).NotTo(HaveOccurred())
			}
			fakeServer.Mux.HandleFunc("POST /servers/server-id/action", func(w http.ResponseWriter, r *http.Request) {
				serverActionHandler(w, r)
			})

			serverDeleteHandler = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusAccepted)
			}
			fakeServer.Mux.HandleFunc("DELETE /servers/server-id", func(w http.ResponseWriter, r *http.Request) {
				serverDeleteHandler(w, r)
			})
		})

		When("the identity is already stored", func() {
			It("does not query Nova for it", func(ctx SpecContext) {
				// Without aggregates onboarding requeues before any Nova call;
				// an identity lookup would hit an unhandled route and fail.
				result, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			})
		})

		When("SkipTests is set to true", func() {
			BeforeEach(func(ctx SpecContext) {
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Spec.SkipTests = true
				hv.Spec.HighAvailability = true
				Expect(k8sClient.Update(ctx, hv)).To(Succeed())

				// Simulate aggregates being set by aggregates controller
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
					{Name: testAggregateName, UUID: "uuid-" + testAggregateName},
				}
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())
			})

			It("should update the conditions", func(ctx SpecContext) {
				By("Reconciling to move from Initial to Testing state")
				err := reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Simulating HypervisorInstanceHa controller enabling HA")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeHaEnabled,
					Status:  metav1.ConditionTrue,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "HA is enabled",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Simulating HypervisorComputeService controller enabling compute service")
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeHypervisorDisabled,
					Status:  metav1.ConditionFalse,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Compute service is enabled",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Reconciling again to call completeOnboarding and set RemovingTestAggregate")
				err = reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Verifying onboarding is in RemovingTestAggregate state")
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				onboardingCond := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(onboardingCond).NotTo(BeNil())
				Expect(onboardingCond.Reason).To(Equal(kvmv1.ConditionReasonHandover))

				By("Simulating aggregates controller updating aggregates and setting condition")
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
				}
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeAggregatesUpdated,
					Status:  metav1.ConditionTrue,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Aggregates updated successfully",
				})
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeTraitsUpdated,
					Status:  metav1.ConditionTrue,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Traits updated successfully",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Reconciling once more to complete onboarding and set Ready")
				err = reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Verifying final state")
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.Conditions).To(ContainElement(
					SatisfyAll(
						HaveField("Type", kvmv1.ConditionTypeOnboarding),
						HaveField("Status", metav1.ConditionFalse),
						HaveField("Reason", kvmv1.ConditionReasonSucceeded),
					),
				))
			})
		})
		When("SkipTests is set to false", func() {
			BeforeEach(func(ctx SpecContext) {
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Spec.SkipTests = false
				hv.Spec.HighAvailability = true
				Expect(k8sClient.Update(ctx, hv)).To(Succeed())

				// Simulate aggregates being set by aggregates controller
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
					{Name: testAggregateName, UUID: "uuid-" + testAggregateName},
				}
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())
			})

			It("should update the conditions", func(ctx SpecContext) {
				By("Reconciling to run tests")
				err := reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Reconciling again after server is active")
				err = reconcileLoop(ctx, 1)
				Expect(err).NotTo(HaveOccurred())

				By("Simulating HypervisorInstanceHa controller enabling HA")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeHaEnabled,
					Status:  metav1.ConditionTrue,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "HA is enabled",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Simulating HypervisorComputeService controller enabling compute service")
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeHypervisorDisabled,
					Status:  metav1.ConditionFalse,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Compute service is enabled",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Simulating aggregates controller setting condition after removing test aggregate")
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				hv.Status.Aggregates = []kvmv1.Aggregate{
					{Name: availabilityZone, UUID: "uuid-" + availabilityZone},
				}
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeAggregatesUpdated,
					Status:  metav1.ConditionTrue,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Aggregates updated successfully",
				})
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:    kvmv1.ConditionTypeTraitsUpdated,
					Status:  metav1.ConditionTrue,
					Reason:  kvmv1.ConditionReasonSucceeded,
					Message: "Traits updated successfully",
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				By("Reconciling to complete onboarding after aggregates and traits conditions are set")
				err = reconcileLoop(ctx, 5)
				Expect(err).NotTo(HaveOccurred())

				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.Conditions).To(ContainElement(
					SatisfyAll(
						HaveField("Type", kvmv1.ConditionTypeOnboarding),
						HaveField("Status", metav1.ConditionFalse),
						HaveField("Reason", kvmv1.ConditionReasonSucceeded),
					),
				))
			})
		})

		When("smoke test times out waiting for console output", func() {
			var serverDeletedCalled bool

			BeforeEach(func(ctx SpecContext) {
				By("Overriding HV status to Testing state")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:   kvmv1.ConditionTypeOnboarding,
					Status: metav1.ConditionTrue,
					Reason: kvmv1.ConditionReasonTesting,
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				// Construct the server name the controller will look for.
				serverName := fmt.Sprintf("%s-%s-%s", testPrefixName, hypervisorName, string(hv.UID))
				detailCallCount := 0

				// On the first reconcile GET /servers/detail returns empty so the controller
				// creates the server via POST (no launched_at → timeout cannot fire yet).
				// On the second reconcile GET /servers/detail returns the ACTIVE server with a
				// stale launched_at so createOrGetTestServer takes the "already-running" path and
				// smokeTest fires the timeout.
				serverDetailHandler = func(w http.ResponseWriter, _ *http.Request) {
					if detailCallCount == 0 {
						detailCallCount++
						_, err := fmt.Fprint(w, emptyServersBody)
						Expect(err).NotTo(HaveOccurred())
					} else {
						_, err := fmt.Fprintf(w,
							`{"servers": [{"id": "server-id", "name": %q, "status": "ACTIVE", "OS-SRV-USG:launched_at": "2025-01-01T12:00:00.000000"}], "servers_links": []}`,
							serverName)
						Expect(err).NotTo(HaveOccurred())
					}
				}

				// Set the clock to 6 minutes after the launched_at above (past the 5-minute deadline).
				onboardingReconciler.Clock = clocktesting.NewFakeClock(time.Date(2025, 1, 1, 12, 6, 0, 0, time.UTC))
				serverDeletedCalled = false

				// Console output that does NOT contain the server name, so the timeout path is exercised.
				serverActionHandler = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, err := fmt.Fprint(w, `{"output": "some unrelated console output\n"}`)
					Expect(err).NotTo(HaveOccurred())
				}
				serverDeleteHandler = func(w http.ResponseWriter, _ *http.Request) {
					serverDeletedCalled = true
					w.WriteHeader(http.StatusAccepted)
				}
			})

			It("should delete the stalled server and record a timeout in the status", func(ctx SpecContext) {
				By("First reconcile: controller creates the ACTIVE server; launched_at is absent so timeout does not fire yet")
				_, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				By("Second reconcile: GET /servers/detail returns the stale server; timeout fires and the server is deleted")
				_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				By("Verifying the timed-out server was deleted")
				Expect(serverDeletedCalled).To(BeTrue())

				By("Verifying the onboarding condition message indicates a timeout")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				onboardingCond := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(onboardingCond).NotTo(BeNil())
				Expect(onboardingCond.Reason).To(Equal(kvmv1.ConditionReasonTesting))
				Expect(onboardingCond.Message).To(ContainSubstring("timeout"))
			})
		})

		When("the smoke test cannot be scheduled", func() {
			var serverDeleted bool

			BeforeEach(func(ctx SpecContext) {
				By("Overriding HV status to Testing state")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:   kvmv1.ConditionTypeOnboarding,
					Status: metav1.ConditionTrue,
					Reason: kvmv1.ConditionReasonTesting,
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				serverName := fmt.Sprintf("%s-%s-%s", testPrefixName, hypervisorName, string(hv.UID))

				// GET /servers/detail returns the test server in ERROR state.
				serverDetailHandler = func(w http.ResponseWriter, _ *http.Request) {
					_, err := fmt.Fprintf(w,
						`{"servers": [{"id": "server-id", "name": %q, "status": "ERROR"}], "servers_links": []}`,
						serverName)
					Expect(err).NotTo(HaveOccurred())
				}

				fakeServer.Mux.HandleFunc("GET /servers/server-id", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, err := fmt.Fprintf(w,
						`{"server": {"id": "server-id", "name": %q, "status": "ERROR", "fault": {"message": "No valid host was found. There are not enough hosts available.", "code": 500}}}`,
						serverName)
					Expect(err).NotTo(HaveOccurred())
				})

				serverDeleteHandler = func(w http.ResponseWriter, _ *http.Request) {
					serverDeleted = true
					w.WriteHeader(http.StatusAccepted)
				}
			})

			It("clears the identity to re-resolve it", func(ctx SpecContext) {
				result, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				Expect(serverDeleted).To(BeTrue())

				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				Expect(hv.Status.ServiceID).To(BeEmpty())
				condition := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(condition).NotTo(BeNil())
				Expect(condition.Reason).To(Equal(kvmv1.ConditionReasonInitial))
				Expect(condition.Message).To(ContainSubstring("cannot be scheduled"))
			})
		})

		When("the test server ended up in an error state", func() {
			var (
				serverDeleteCalls         int
				orphanedVolumeDeleteCalls int
				liveVolumeDeleteCalls     int
				inUseVolumeDeleteCalls    int
			)

			BeforeEach(func(ctx SpecContext) {
				By("Overriding HV status to Testing state")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
					Type:   kvmv1.ConditionTypeOnboarding,
					Status: metav1.ConditionTrue,
					Reason: kvmv1.ConditionReasonTesting,
				})
				Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

				// Construct the server name the controller will look for.
				serverName := fmt.Sprintf("%s-%s-%s", testPrefixName, hypervisorName, string(hv.UID))

				// GET /servers/detail returns the test server in ERROR state.
				serverDetailHandler = func(w http.ResponseWriter, _ *http.Request) {
					_, err := fmt.Fprintf(w,
						`{"servers": [{"id": "server-id", "name": %q, "status": "ERROR"}], "servers_links": []}`,
						serverName)
					Expect(err).NotTo(HaveOccurred())
				}

				// The unfiltered server list holds an unrelated live instance
				// whose boot volume must not be deleted.
				serverListHandler = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, err := fmt.Fprint(w, `{"servers": [{"id": "c48f6247-abe4-4a24-824e-e820f-afd1c2bc7521", "name": "live-instance", "status": "ACTIVE"}]}`)
					Expect(err).NotTo(HaveOccurred())
				}

				fakeServer.Mux.HandleFunc("GET /servers/server-id", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, err := fmt.Fprint(w, `{"server": {"id": "server-id", "name": "server-id", "status": "ERROR", "fault": {"message": "Build of instance 77b7129b-aecb-4d6e-820f-afd1c2bc7521 aborted: VolumeLimitExceeded: Maximum number of volumes allowed (100) exceeded for quota 'volumes_premium'."}}}`)
					Expect(err).NotTo(HaveOccurred())
				})

				serverDeleteHandler = func(w http.ResponseWriter, _ *http.Request) {
					serverDeleteCalls++
					w.WriteHeader(http.StatusAccepted)
				}

				// Three volumes: an orphaned boot volume (instance gone), the
				// boot volume of the live instance (instance exists), and an
				// in-use volume (attached).
				volumeListHandler = func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Add("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, err := fmt.Fprint(w, `{"volumes": [
						{"id": "orphaned-volume-id", "name": "77b7129b-aecb-4d6e-820f-afd1c2bc7521", "status": "available"},
						{"id": "live-instance-volume-id", "name": "c48f6247-abe4-4a24-824e-e820f-afd1c2bc7521", "status": "available"},
						{"id": "in-use-volume-id", "name": "in-use-volume-id", "status": "in-use"}
					]}`)
					Expect(err).NotTo(HaveOccurred())
				}
				fakeServer.Mux.HandleFunc("DELETE /volumes/orphaned-volume-id", func(w http.ResponseWriter, _ *http.Request) {
					orphanedVolumeDeleteCalls++
					w.WriteHeader(http.StatusAccepted)
				})
				fakeServer.Mux.HandleFunc("DELETE /volumes/live-instance-volume-id", func(w http.ResponseWriter, _ *http.Request) {
					liveVolumeDeleteCalls++
					w.WriteHeader(http.StatusAccepted)
				})
				fakeServer.Mux.HandleFunc("DELETE /volumes/in-use-volume-id", func(w http.ResponseWriter, _ *http.Request) {
					inUseVolumeDeleteCalls++
					w.WriteHeader(http.StatusAccepted)
				})
			})

			It("should delete the server and the orphaned volume and record the fault", func(ctx SpecContext) {
				_, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
				Expect(err).NotTo(HaveOccurred())

				By("Verifying the failed server was deleted")
				Expect(serverDeleteCalls).To(Equal(1))

				By("Verifying only the orphaned volume was deleted")
				Expect(orphanedVolumeDeleteCalls).To(Equal(1))
				Expect(liveVolumeDeleteCalls).To(BeZero())
				Expect(inUseVolumeDeleteCalls).To(BeZero())

				By("Verifying the onboarding condition records the fault")
				hv := &kvmv1.Hypervisor{}
				Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
				onboardingCond := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
				Expect(onboardingCond).NotTo(BeNil())
				Expect(onboardingCond.Reason).To(Equal(kvmv1.ConditionReasonTesting))
				Expect(onboardingCond.Message).To(ContainSubstring("VolumeLimitExceeded"))
			})
		})

	})

	Context("auto maintenance offboarding handoff", func() {
		It("should clear the onboarding condition and the stored identity while offboarded", func(ctx SpecContext) {
			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			hv.Status.HypervisorID = "hypervisor-1234"
			hv.Status.ServiceID = "service-1234"
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			// The controller owns the Initial condition it writes here.
			_, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			By("Entering auto maintenance with the host offboarded")
			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			hv.Spec.Maintenance = kvmv1.MaintenanceAuto
			Expect(k8sClient.Update(ctx, hv)).To(Succeed())
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOffboarded,
				Status:  metav1.ConditionTrue,
				Reason:  "Offboarded",
				Message: "Offboarding successful",
			})
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).To(BeNil())
			Expect(hv.Status.HypervisorID).To(BeEmpty())
			Expect(hv.Status.ServiceID).To(BeEmpty())
		})

		It("should keep the onboarding condition while HA is still enabled", func(ctx SpecContext) {
			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			hv.Status.HypervisorID = "hypervisor-1234"
			hv.Status.ServiceID = "service-1234"
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			// The controller owns the Initial condition it writes here.
			_, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			By("Entering auto maintenance with the host offboarded but HA still enabled")
			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			hv.Spec.Maintenance = kvmv1.MaintenanceAuto
			Expect(k8sClient.Update(ctx, hv)).To(Succeed())
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOffboarded,
				Status:  metav1.ConditionTrue,
				Reason:  "Offboarded",
				Message: "Offboarding successful",
			})
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeHaEnabled,
				Status:  metav1.ConditionTrue,
				Reason:  "Enabled",
				Message: "HA enabled",
			})
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).NotTo(BeNil(),
				"kvm-ha-service must see Onboarding until HA is disabled")

			By("kvm-ha-service disabling HA")
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeHaEnabled,
				Status:  metav1.ConditionFalse,
				Reason:  kvmv1.ConditionReasonHaEvicted,
				Message: "High availability disabled due to eviction",
			})
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).To(BeNil())
			Expect(hv.Status.HypervisorID).To(BeEmpty())
			Expect(hv.Status.ServiceID).To(BeEmpty())
		})

		It("should wait for offboarding and eviction state to clear before starting Initial onboarding", func(ctx SpecContext) {
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/detail", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Add("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprintf(w, HypervisorWithServers, serviceId, "", hypervisorName)
				Expect(err).NotTo(HaveOccurred())
			})

			By("Seeding a cleared identity with offboarding and eviction still set")
			hv := &kvmv1.Hypervisor{}
			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			hv.Status.Evicted = true
			meta.SetStatusCondition(&hv.Status.Conditions, metav1.Condition{
				Type:    kvmv1.ConditionTypeOffboarded,
				Status:  metav1.ConditionTrue,
				Reason:  "Offboarded",
				Message: "Offboarding successful",
			})
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			_, err := onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).To(BeNil(),
				"onboarding must wait while offboarding or eviction is still set")

			By("Clearing eviction but keeping the Offboarded condition")
			hv.Status.Evicted = false
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).To(BeNil())

			By("Pruning the Offboarded condition")
			meta.RemoveStatusCondition(&hv.Status.Conditions, kvmv1.ConditionTypeOffboarded)
			Expect(k8sClient.Status().Update(ctx, hv)).To(Succeed())

			_, err = onboardingReconciler.Reconcile(ctx, reconcileReq)
			Expect(err).NotTo(HaveOccurred())

			Expect(k8sClient.Get(ctx, namespacedName, hv)).To(Succeed())
			onboardingCond := meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)
			Expect(onboardingCond).NotTo(BeNil())
			Expect(onboardingCond.Status).To(Equal(metav1.ConditionTrue))
			Expect(onboardingCond.Reason).To(Equal(kvmv1.ConditionReasonInitial))
			Expect(hv.Status.HypervisorID).To(Equal(hypervisorId))
			Expect(hv.Status.ServiceID).To(Equal(serviceId))
		})
	})
})
