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

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/testhelper"
	gcclient "github.com/gophercloud/gophercloud/v2/testhelper/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
)

// These specs pin the computeservice reconciler as the single writer of the
// Nova compute service state. The fake Nova serves the host-filtered service
// list and records every service PUT. Service writes are counted, and every
// assertion on them is absolute, so an unexpected controller PUT fails the
// spec. Only the "no service id" spec additionally asserts that no list
// request was made; reads are otherwise not counted.

const (
	hypervisorName = "test-hypervisor"
	serviceID      = "test-service-id"
)

var (
	// onboardingSucceeded and onboardingInProgress are the Onboarding
	// conditions the specs seed. They are copied by value into the
	// Hypervisor status, so sharing the pointers is safe.
	onboardingSucceeded = &metav1.Condition{
		Type:    kvmv1.ConditionTypeOnboarding,
		Status:  metav1.ConditionFalse,
		Reason:  kvmv1.ConditionReasonSucceeded,
		Message: "onboarding completed",
	}
	onboardingInProgress = &metav1.Condition{
		Type:    kvmv1.ConditionTypeOnboarding,
		Status:  metav1.ConditionTrue,
		Reason:  kvmv1.ConditionReasonOnboarding,
		Message: "onboarding in progress",
	}
)

// hypervisorOpts seeds one Hypervisor for a spec.
type hypervisorOpts struct {
	maintenance string
	lifecycle   bool
	// onboarding is the Onboarding condition to seed; nil seeds none.
	onboarding *metav1.Condition
	serviceID  string
}

// novaRecord is one row of the fake Nova service list for the host under
// test. Host and binary are fixed to hypervisorName and nova-compute.
type novaRecord struct {
	ID     string
	Status string
}

// novaFixture is the fake Nova of one spec. The fields are mutex-protected
// because the HTTP handlers run in server goroutines while the spec asserts
// on the same state.
type novaFixture struct {
	mu sync.Mutex

	client *gophercloud.ServiceClient

	listReq int
	putReq  int
	putBody []map[string]any

	// putResponseID and putResponseStatus override the PUT answer. Empty
	// values mean echo: the requested id and the status the request asked
	// for, as a healthy Nova confirms.
	putResponseID     string
	putResponseStatus string

	// onPut runs inside the PUT handler before the answer is sent, so a
	// spec can observe the cluster at the moment of the write.
	onPut func(ctx context.Context)
}

// nova is the fake Nova of the running spec, set by seedNova. Specs run
// serially, so a single package variable is safe.
var nova *novaFixture

// seedHypervisor creates the Hypervisor with the given spec and status
// fields and registers its deletion.
func seedHypervisor(ctx SpecContext, opts hypervisorOpts) {
	hv := &kvmv1.Hypervisor{
		Name: hypervisorName,
		Spec: kvmv1.HypervisorSpec{
			Maintenance:      opts.maintenance,
			LifecycleEnabled: opts.lifecycle,
		},
	}
	Expect(k8sClient.Create(ctx, hv)).To(Succeed())
	DeferCleanup(func(ctx SpecContext) {
		Expect(k8sClient.Delete(ctx, hv)).To(Succeed())
	})

	fresh := &kvmv1.Hypervisor{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: hypervisorName}, fresh)).To(Succeed())
	fresh.Status.ServiceID = opts.serviceID
	if opts.onboarding != nil {
		meta.SetStatusCondition(&fresh.Status.Conditions, *opts.onboarding)
	}
	Expect(k8sClient.Status().Update(ctx, fresh)).To(Succeed())
}

// seedNova installs the fake Nova: the host-filtered service list built from
// records, and a PUT handler that records every service write. The fixture is
// stored in nova, which reconcileOnce reads, and also returned.
func seedNova(records ...novaRecord) *novaFixture {
	fakeServer := testhelper.SetupHTTP()
	DeferCleanup(fakeServer.Teardown)

	f := &novaFixture{}

	// Fail any request the fake Nova does not model.
	fakeServer.Mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		Fail("unhandled request to fake Nova server: " + r.Method + " " + r.URL.Path)
	})

	fakeServer.Mux.HandleFunc("GET /os-services", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.listReq++
		f.mu.Unlock()
		Expect(r.URL.Query().Get("host")).To(Equal(hypervisorName))
		Expect(r.URL.Query().Get("binary")).To(Equal("nova-compute"))
		Expect(r.Header.Get("X-OpenStack-Nova-API-Version")).To(Equal("2.90"))

		rows := make([]map[string]any, 0, len(records))
		for _, rec := range records {
			rows = append(rows, map[string]any{
				"id":     rec.ID,
				"host":   hypervisorName,
				"binary": "nova-compute",
				"status": rec.Status,
			})
		}
		body, err := json.Marshal(map[string]any{"services": rows})
		Expect(err).To(Succeed())
		w.Header().Add("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err = w.Write(body)
		Expect(err).To(Succeed())
	})

	fakeServer.Mux.HandleFunc("PUT /os-services/{service_id}", func(w http.ResponseWriter, r *http.Request) {
		Expect(r.PathValue("service_id")).To(Equal(serviceID))

		raw, err := io.ReadAll(r.Body)
		Expect(err).To(Succeed())
		defer r.Body.Close()
		var request map[string]any
		Expect(json.Unmarshal(raw, &request)).To(Succeed())

		f.mu.Lock()
		f.putReq++
		f.putBody = append(f.putBody, request)
		onPut := f.onPut
		respID := serviceID
		respStatus, _ := request["status"].(string)
		if f.putResponseID != "" {
			respID = f.putResponseID
		}
		if f.putResponseStatus != "" {
			respStatus = f.putResponseStatus
		}
		f.mu.Unlock()

		if onPut != nil {
			onPut(context.Background())
		}

		body, err := json.Marshal(map[string]any{"service": map[string]any{
			"id":     respID,
			"host":   hypervisorName,
			"binary": "nova-compute",
			"status": respStatus,
		}})
		Expect(err).To(Succeed())
		w.Header().Add("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err = w.Write(body)
		Expect(err).To(Succeed())
	})

	f.client = gcclient.ServiceClient(fakeServer)
	f.client.Type = "compute"
	f.client.Microversion = "2.90"

	nova = f
	return f
}

func (f *novaFixture) listRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listReq
}

func (f *novaFixture) putRequests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.putReq
}

func (f *novaFixture) putBodies() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.putBody...)
}

// reconcileOnce runs one reconcile for the Hypervisor under test against
// the fixture Nova and returns the error.
func reconcileOnce(ctx SpecContext) error {
	r := &Reconciler{
		Client:        k8sClient,
		Scheme:        k8sClient.Scheme(),
		ComputeClient: nova.client,
	}
	_, err := r.Reconcile(ctx, ctrl.Request{Name: hypervisorName})
	return err
}

// getDisabledCondition reads the HypervisorDisabled condition of the host
// under test; nil if absent.
func getDisabledCondition(ctx context.Context) *metav1.Condition {
	hv := &kvmv1.Hypervisor{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: hypervisorName}, hv)).To(Succeed())
	return meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeHypervisorDisabled)
}

// fieldManagers lists the SSA field managers recorded on the Hypervisor.
func fieldManagers(ctx context.Context, name string) []string {
	hv := &kvmv1.Hypervisor{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, hv)).To(Succeed())
	managers := make([]string, 0, len(hv.ManagedFields))
	for _, mf := range hv.ManagedFields {
		managers = append(managers, mf.Manager)
	}
	return managers
}

var _ = Describe("ComputeService Controller", func() {
	Describe("Reconcile", func() {
		Context("disables an enabled service", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova(novaRecord{ID: serviceID, Status: "enabled"})
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceAuto,
					lifecycle:   true,
					onboarding:  onboardingSucceeded,
					serviceID:   serviceID,
				})
			})

			It("disables the service once and acknowledges it", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(Succeed())

				Expect(nova.putRequests()).To(Equal(1))
				Expect(nova.putBodies()[0]).To(HaveKeyWithValue("status", "disabled"))
				Expect(nova.putBodies()[0]).ToNot(HaveKey("forced_down"))

				cond := getDisabledCondition(ctx)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionTrue))
				Expect(cond.Reason).To(Equal(kvmv1.ConditionReasonSucceeded))

				By("recording the acknowledgement under the controller's field owner")
				Expect(fieldManagers(ctx, hypervisorName)).To(ContainElement(ControllerName))
			})
		})

		Context("leaves a disabled service alone and repairs the condition", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova(novaRecord{ID: serviceID, Status: "disabled"})
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceAuto,
					lifecycle:   true,
					onboarding:  onboardingSucceeded,
					serviceID:   serviceID,
				})
			})

			It("writes the missing condition without a service write", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(Succeed())

				Expect(nova.putRequests()).To(Equal(0))

				cond := getDisabledCondition(ctx)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionTrue))
				Expect(cond.Reason).To(Equal(kvmv1.ConditionReasonSucceeded))
			})
		})

		Context("enables when maintenance is unset and writes the condition first", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova(novaRecord{ID: serviceID, Status: "disabled"})
				nova.onPut = func(ctx context.Context) {
					cond := getDisabledCondition(ctx)
					Expect(cond).NotTo(BeNil(),
						"the condition must be False before the enable PUT; a crash after this point must leave migration blocked")
					Expect(cond.Status).To(Equal(metav1.ConditionFalse),
						"a False condition is no disable acknowledgement, so a crash after this point must leave migration blocked")
				}
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceUnset,
					lifecycle:   true,
					serviceID:   serviceID,
				})
			})

			It("clears the condition before enabling the service", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(Succeed())

				Expect(nova.putRequests()).To(Equal(1))
				Expect(nova.putBodies()[0]).To(HaveKeyWithValue("status", "enabled"))
				Expect(nova.putBodies()[0]).To(HaveKeyWithValue("forced_down", false))

				cond := getDisabledCondition(ctx)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).To(Equal(kvmv1.ConditionReasonSucceeded))
			})
		})

		Context("takes no opinion for ha", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova(novaRecord{ID: serviceID, Status: "disabled"})
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceHA,
					lifecycle:   true,
					onboarding:  onboardingInProgress,
					serviceID:   serviceID,
				})
			})

			It("sends no service write and writes no condition", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(Succeed())

				Expect(nova.putRequests()).To(Equal(0))
				Expect(getDisabledCondition(ctx)).To(BeNil())
			})
		})

		Context("does nothing without a service id", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova()
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceUnset,
					lifecycle:   true,
					onboarding:  onboardingSucceeded,
				})
			})

			It("does not talk to Nova", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(Succeed())

				Expect(nova.listRequests()).To(Equal(0))
				Expect(nova.putRequests()).To(Equal(0))
			})
		})

		Context("reports a recorded service that Nova does not list", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova()
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceAuto,
					lifecycle:   true,
					onboarding:  onboardingSucceeded,
					serviceID:   serviceID,
				})
			})

			It("fails with Unknown/ServiceNotFound and no service write", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(HaveOccurred())

				Expect(nova.putRequests()).To(Equal(0))

				cond := getDisabledCondition(ctx)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionUnknown))
				Expect(cond.Reason).To(Equal(kvmv1.ConditionReasonServiceNotFound))
			})
		})

		Context("refuses ambiguous host records", func() {
			BeforeEach(func(ctx SpecContext) {
				// Two records carrying the recorded id are ambiguous under
				// any matching rule.
				nova = seedNova(
					novaRecord{ID: serviceID, Status: "disabled"},
					novaRecord{ID: serviceID, Status: "disabled"},
				)
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceAuto,
					lifecycle:   true,
					onboarding:  onboardingSucceeded,
					serviceID:   serviceID,
				})
			})

			It("fails without a service write and records Unknown/Failed", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(HaveOccurred())

				Expect(nova.putRequests()).To(Equal(0))

				cond := getDisabledCondition(ctx)
				Expect(cond).NotTo(BeNil())
				Expect(cond.Status).To(Equal(metav1.ConditionUnknown))
				Expect(cond.Reason).To(Equal(kvmv1.ConditionReasonFailed))
			})
		})

		Context("refuses a mismatched put response", func() {
			BeforeEach(func(ctx SpecContext) {
				nova = seedNova(novaRecord{ID: serviceID, Status: "enabled"})
				// The API confirms the disable request as still enabled.
				nova.putResponseStatus = "enabled"
				seedHypervisor(ctx, hypervisorOpts{
					maintenance: kvmv1.MaintenanceAuto,
					lifecycle:   true,
					onboarding:  onboardingSucceeded,
					serviceID:   serviceID,
				})
			})

			It("fails and keeps the condition from claiming disabled", func(ctx SpecContext) {
				Expect(reconcileOnce(ctx)).To(HaveOccurred())

				Expect(nova.putRequests()).To(Equal(1))

				cond := getDisabledCondition(ctx)
				Expect(cond).NotTo(BeNil())
				// Unknown is no disable acknowledgement, so migration
				// stays blocked despite the failed write.
				Expect(cond.Status).To(Equal(metav1.ConditionUnknown))
				Expect(cond.Reason).To(Equal(kvmv1.ConditionReasonFailed))
			})
		})
	})
})
