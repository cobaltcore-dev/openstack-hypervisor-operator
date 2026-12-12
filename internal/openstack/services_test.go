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

package openstack

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gophercloud/gophercloud/v2/openstack/compute/v2/services"
	"github.com/gophercloud/gophercloud/v2/testhelper"
	"github.com/gophercloud/gophercloud/v2/testhelper/client"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Service helpers", func() {
	var (
		fakeServer testhelper.FakeServer
		ctx        context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()
		fakeServer = testhelper.SetupHTTP()
		DeferCleanup(fakeServer.Teardown)
	})

	Describe("UpdateService", func() {
		It("uses the cached serviceID when valid", func() {
			fakeServer.Mux.HandleFunc("PUT /os-services/svc-cached", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"service": {"id": "svc-cached", "status": "enabled", "state": "up"}}`)
				Expect(err).NotTo(HaveOccurred())
			})

			svc, err := UpdateService(ctx, client.ServiceClient(fakeServer), "svc-cached", "hv-1", services.UpdateOpts{Status: services.ServiceEnabled})
			Expect(err).NotTo(HaveOccurred())
			Expect(svc.ID).To(Equal("svc-cached"))
		})

		It("resolves and updates the current service when the cache is empty", func() {
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/hv-1", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"hypervisor": {"id": "hv-1", "hypervisor_version": 2002000, "service": {"id": "svc-current"}}}`)
				Expect(err).NotTo(HaveOccurred())
			})
			fakeServer.Mux.HandleFunc("PUT /os-services/svc-current", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"service": {"id": "svc-current", "status": "enabled", "state": "up"}}`)
				Expect(err).NotTo(HaveOccurred())
			})

			svc, err := UpdateService(ctx, client.ServiceClient(fakeServer), "", "hv-1", services.UpdateOpts{Status: services.ServiceEnabled})
			Expect(err).NotTo(HaveOccurred())
			Expect(svc.ID).To(Equal("svc-current"))
		})

		It("falls back to GetHypervisor when the cached serviceID returns 404", func() {
			fakeServer.Mux.HandleFunc("PUT /os-services/svc-stale", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			})
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/hv-1", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"hypervisor": {"id": "hv-1", "hypervisor_version": 2002000, "service": {"id": "svc-new"}}}`)
				Expect(err).NotTo(HaveOccurred())
			})
			fakeServer.Mux.HandleFunc("PUT /os-services/svc-new", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"service": {"id": "svc-new", "status": "enabled", "state": "up"}}`)
				Expect(err).NotTo(HaveOccurred())
			})

			svc, err := UpdateService(ctx, client.ServiceClient(fakeServer), "svc-stale", "hv-1", services.UpdateOpts{Status: services.ServiceEnabled})
			Expect(err).NotTo(HaveOccurred())
			Expect(svc.ID).To(Equal("svc-new"))
		})

		It("does not retry when the resolved service ID is unchanged", func() {
			var updates int
			fakeServer.Mux.HandleFunc("PUT /os-services/svc-stale", func(w http.ResponseWriter, _ *http.Request) {
				updates++
				w.WriteHeader(http.StatusNotFound)
			})
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/hv-1", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"hypervisor": {"id": "hv-1", "hypervisor_version": 2002000, "service": {"id": "svc-stale"}}}`)
				Expect(err).NotTo(HaveOccurred())
			})

			_, err := UpdateService(ctx, client.ServiceClient(fakeServer), "svc-stale", "hv-1", services.UpdateOpts{Status: services.ServiceEnabled})
			Expect(err).To(HaveOccurred())
			Expect(updates).To(Equal(1))
		})
	})

	Describe("DeleteService", func() {
		It("resolves the current service when the cache is empty", func() {
			var deleted bool
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/hv-1", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"hypervisor": {"id": "hv-1", "hypervisor_version": 2002000, "service": {"id": "svc-current"}}}`)
				Expect(err).NotTo(HaveOccurred())
			})
			fakeServer.Mux.HandleFunc("DELETE /os-services/svc-current", func(w http.ResponseWriter, _ *http.Request) {
				deleted = true
				w.WriteHeader(http.StatusNoContent)
			})

			err := DeleteService(ctx, client.ServiceClient(fakeServer), "", "hv-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(deleted).To(BeTrue())
		})

		It("treats an already absent service as deleted", func() {
			fakeServer.Mux.HandleFunc("DELETE /os-services/svc-stale", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			})
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/hv-1", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			})

			Expect(DeleteService(ctx, client.ServiceClient(fakeServer), "svc-stale", "hv-1")).To(Succeed())
		})

		It("deletes using the cached serviceID and falls back to GetHypervisor on 404", func() {
			var deletedNew bool
			fakeServer.Mux.HandleFunc("DELETE /os-services/svc-stale", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			})
			fakeServer.Mux.HandleFunc("GET /os-hypervisors/hv-1", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, err := fmt.Fprint(w, `{"hypervisor": {"id": "hv-1", "hypervisor_version": 2002000, "service": {"id": "svc-new"}}}`)
				Expect(err).NotTo(HaveOccurred())
			})
			fakeServer.Mux.HandleFunc("DELETE /os-services/svc-new", func(w http.ResponseWriter, _ *http.Request) {
				deletedNew = true
				w.WriteHeader(http.StatusNoContent)
			})

			err := DeleteService(ctx, client.ServiceClient(fakeServer), "svc-stale", "hv-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(deletedNew).To(BeTrue())
		})
	})
})
