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

package integration

import (
	"net/http"
	"os"
	"strings"
	"time"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller"

	mockha "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/integration/mocks/kvmhaservice"
	mockmaintenance "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/integration/mocks/maintenancecontroller"
)

const (
	testRegion = "test-region"
	testZone   = "test-az"
)

func hypervisorLifecycleSpecs() {
	Describe("Hypervisor lifecycle", func() {
		const (
			onboardingHost   = "integration-onboarding"
			offboardingHost  = "integration-offboarding"
			haHost           = "integration-ha"
			metalHost        = "integration-metal"
			gardenerHost     = "integration-gardener"
			decommissionHost = "integration-decommission"
			certificateHost  = "integration-certificate"
		)

		It("creates a certificate for a lifecycle node", func(ctx SpecContext) {
			createLifecycleNode(ctx, certificateHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, certificateHost)
			})

			Eventually(func(g Gomega) {
				certificate := &cmapi.Certificate{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name:      "libvirt-" + certificateHost,
					Namespace: certificateNamespace,
				}, certificate)).To(Succeed())
				g.Expect(certificate.Spec.SecretName).To(Equal("tls-libvirt-" + certificateHost))
				g.Expect(certificate.Spec.CommonName).To(Equal(certificateHost))
				g.Expect(certificate.Spec.DNSNames).To(ContainElement(certificateHost))
				g.Expect(certificate.Spec.IssuerRef.Name).To(Equal(certificateIssuerName))
			}, 20*time.Second, 200*time.Millisecond).Should(Succeed())
		})

		It("onboards a node through the production manager", func(ctx SpecContext) {
			createLifecycleNode(ctx, onboardingHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, onboardingHost)
			})

			fake.RegisterHost(onboardingHost)

			waitForHypervisor(ctx, onboardingHost)
			waitForCondition(ctx, onboardingHost, kvmv1.ConditionTypeOnboarding,
				metav1.ConditionTrue, kvmv1.ConditionReasonHandover)

			Expect(fake.CreatedServerCount()).To(BeNumerically(">", 0),
				"the smoke test must create at least one server")
			Eventually(fake.Servers, 10*time.Second, 100*time.Millisecond).Should(BeEmpty(),
				"the smoke test server must be removed before handover completes")
			Expect(meta.IsStatusConditionTrue(getHypervisor(ctx, onboardingHost).Status.Conditions,
				kvmv1.ConditionTypeHaEnabled)).To(BeFalse(),
				"HA must stay disabled while onboarding is in its test phase")

			By("waiting for onboarding to block at Handover until HA is enabled")
			Consistently(func(g Gomega) {
				hv := getHypervisor(ctx, onboardingHost)
				g.Expect(meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).To(BeTrue())
				g.Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding).Reason).
					To(Equal(kvmv1.ConditionReasonHandover))
				g.Expect(meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeHaEnabled)).To(BeFalse())
			}, 2*time.Second, 200*time.Millisecond).Should(Succeed())

			By("letting kvm-ha-service enable HA at Handover")
			Expect(haService.Enable(ctx, onboardingHost)).To(Succeed())

			waitForCondition(ctx, onboardingHost, kvmv1.ConditionTypeOnboarding,
				metav1.ConditionFalse, kvmv1.ConditionReasonSucceeded)
			waitForCondition(ctx, onboardingHost, kvmv1.ConditionTypeAggregatesUpdated,
				metav1.ConditionTrue, kvmv1.ConditionReasonSucceeded)
			waitForCondition(ctx, onboardingHost, kvmv1.ConditionTypeTraitsUpdated,
				metav1.ConditionTrue, kvmv1.ConditionReasonSucceeded)

			hv := getHypervisor(ctx, onboardingHost)
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding).Message).
				To(Equal("Onboarding completed"))
			Expect(hv.Status.HypervisorID).To(Equal(fake.HypervisorID(onboardingHost)))
			Expect(hv.Status.ServiceID).NotTo(BeEmpty())
			Expect(aggregateNames(hv.Status.Aggregates)).To(ConsistOf(testZone, "prod-aggregate"))
			Expect(aggregateUUID(hv.Status.Aggregates, testZone)).To(Equal("az-uuid-1"))
			Expect(aggregateUUID(hv.Status.Aggregates, "prod-aggregate")).To(Equal("prod-uuid-3"))
			Expect(hv.Status.Traits).To(ContainElement("CUSTOM_INTEGRATION_TRAIT"))
			Expect(fake.AggregatesFor(onboardingHost)).To(ConsistOf(testZone, "prod-aggregate"))
			Expect(haService.Actions()).To(ContainElement(mockha.Action{Enabled: true, Reason: "Handover"}))
		})

		It("offboards an onboarded node through the production manager", func(ctx SpecContext) {
			createLifecycleNode(ctx, offboardingHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, offboardingHost)
			})

			fake.RegisterHost(offboardingHost)
			onboardHost(ctx, offboardingHost)

			By("marking the Hypervisor for termination")
			Eventually(func() error {
				hv := &kvmv1.Hypervisor{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: offboardingHost}, hv); err != nil {
					return err
				}
				hv.Spec.Maintenance = kvmv1.MaintenanceTermination
				return k8sClient.Update(ctx, hv)
			}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

			By("waiting for the eviction to complete")
			waitForCondition(ctx, offboardingHost, kvmv1.ConditionTypeEvicting,
				metav1.ConditionFalse, kvmv1.ConditionReasonSucceeded)
			Expect(fake.ServiceStatus()).To(Equal("disabled"))
			Eventually(func(g Gomega) {
				ev := &kvmv1.Eviction{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: offboardingHost}, ev)).To(Succeed())
				g.Expect(meta.IsStatusConditionFalse(ev.Status.Conditions, kvmv1.ConditionTypeEvicting)).To(BeTrue())
			}, 30*time.Second, 200*time.Millisecond).Should(Succeed())

			By("waiting for the maintenance controller to taint the node")
			Eventually(func(g Gomega) {
				node := &corev1.Node{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: offboardingHost}, node)).To(Succeed())
				g.Expect(node.Spec.Taints).To(ContainElement(corev1.Taint{
					Key:    controller.TaintKeyOffboarding,
					Effect: corev1.TaintEffectNoExecute,
				}))
			}, 30*time.Second, 200*time.Millisecond).Should(Succeed())

			By("waiting for the offboarding controller to remove the external state")
			waitForCondition(ctx, offboardingHost, kvmv1.ConditionTypeOffboarded,
				metav1.ConditionTrue, "Offboarded")

			hv := getHypervisor(ctx, offboardingHost)
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOffboarded).Message).
				To(Equal("Offboarding successful"))
			Expect(hv.Status.Aggregates).To(BeEmpty())
			Expect(fake.AggregatesFor(offboardingHost)).To(BeEmpty())
			Expect(fake.ServiceDeleted()).To(BeTrue())
			Expect(fake.ResourceProviderDeleted()).To(BeTrue())
			Expect(meta.IsStatusConditionTrue(hv.Status.Conditions, kvmv1.ConditionTypeAgentPodsEvicted)).To(BeTrue())

			By("keeping the onboarding condition visible until kvm-ha-service disables HA")
			Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).NotTo(BeNil())
			Expect(hv.Status.ServiceID).NotTo(BeEmpty())

			By("keeping maintenance capacity available while HA is still enabled")
			Eventually(func(g Gomega) {
				pdb := &policyv1.PodDisruptionBudget{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: "maint-" + offboardingHost, Namespace: controller.MaintenanceNamespace,
				}, pdb)).To(Succeed())
				g.Expect(pdb.Spec.MinAvailable.IntVal).To(Equal(int32(1)))

				deployment := &appsv1.Deployment{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: "maint-" + offboardingHost, Namespace: controller.MaintenanceNamespace,
				}, deployment)).To(Succeed())
				g.Expect(*deployment.Spec.Replicas).To(Equal(int32(1)))
			}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

			By("letting kvm-ha-service disable HA")
			Expect(haService.Disable(ctx, offboardingHost)).To(Succeed())

			By("releasing maintenance capacity after HA is disabled")
			Eventually(func(g Gomega) {
				pdb := &policyv1.PodDisruptionBudget{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: "maint-" + offboardingHost, Namespace: controller.MaintenanceNamespace,
				}, pdb)).To(Succeed())
				g.Expect(pdb.Spec.MinAvailable.IntVal).To(Equal(int32(0)))

				deployment := &appsv1.Deployment{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Name: "maint-" + offboardingHost, Namespace: controller.MaintenanceNamespace,
				}, deployment)).To(Succeed())
				g.Expect(*deployment.Spec.Replicas).To(Equal(int32(0)))
			}, 30*time.Second, 200*time.Millisecond).Should(Succeed())

			By("clearing the onboarding state after HA is disabled")
			Eventually(func(g Gomega) {
				hv := getHypervisor(ctx, offboardingHost)
				g.Expect(meta.FindStatusCondition(hv.Status.Conditions, kvmv1.ConditionTypeOnboarding)).To(BeNil())
				g.Expect(hv.Status.ServiceID).To(BeEmpty())
			}, 30*time.Second, 200*time.Millisecond).Should(Succeed())

			Expect(haService.Actions()).To(ContainElements(
				mockha.Action{Enabled: true, Reason: "Handover"},
				mockha.Action{Enabled: false, Reason: kvmv1.ConditionReasonHaEvicted},
			))
		})

		It("leaves compute service enablement to kvm-ha-service in HA maintenance", func(ctx SpecContext) {
			createLifecycleNode(ctx, haHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, haHost)
			})

			fake.RegisterHost(haHost)
			onboardHost(ctx, haHost)

			By("marking the Hypervisor as HA-owned maintenance")
			Eventually(func() error {
				hv := &kvmv1.Hypervisor{}
				if err := k8sClient.Get(ctx, types.NamespacedName{Name: haHost}, hv); err != nil {
					return err
				}
				hv.Spec.Maintenance = kvmv1.MaintenanceHA
				return k8sClient.Update(ctx, hv)
			}, 10*time.Second, 100*time.Millisecond).Should(Succeed())

			By("not creating an Eviction or changing the Nova service")
			Consistently(func(g Gomega) {
				ev := &kvmv1.Eviction{}
				err := k8sClient.Get(ctx, types.NamespacedName{Name: haHost}, ev)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
				g.Expect(fake.ServiceStatus()).To(Equal("enabled"))
			}, 2*time.Second, 200*time.Millisecond).Should(Succeed())
		})

		It("runs the metal maintenance profile", func(ctx SpecContext) {
			createLifecycleNode(ctx, metalHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, metalHost)
			})
			fake.RegisterHost(metalHost)
			onboardHost(ctx, metalHost)

			By("requesting maintenance from the metal-maintenance profile")
			Expect(maintenanceController.SetMaintenanceNeeded(ctx, metalHost, true)).To(Succeed())
			Expect(maintenanceController.SetHypervisorMaintenance(ctx, metalHost,
				mockmaintenance.MetalMaintenance, kvmv1.MaintenanceAuto)).To(Succeed())
			waitForCondition(ctx, metalHost, kvmv1.ConditionTypeOffboarded,
				metav1.ConditionTrue, "Offboarded")

			By("letting kvm-ha-service disable HA")
			Expect(haService.Disable(ctx, metalHost)).To(Succeed())

			By("signalling maintenance approval to Gardener")
			Expect(maintenanceController.MarkMaintenanceApproved(ctx, metalHost, mockmaintenance.MetalMaintenance)).To(Succeed())
			Eventually(func(g Gomega) {
				node := &corev1.Node{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: metalHost}, node)).To(Succeed())
				g.Expect(node.Labels).To(HaveKeyWithValue("metal.ironcore.dev/maintenance-approved", "true"))
			}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

			By("returning the host to operational state")
			Expect(maintenanceController.SetMaintenanceNeeded(ctx, metalHost, false)).To(Succeed())
			Expect(maintenanceController.ClearMaintenanceApproved(ctx, metalHost, mockmaintenance.MetalMaintenance)).To(Succeed())
			fake.RestoreHost(metalHost)
			Expect(maintenanceController.SetHypervisorMaintenance(ctx, metalHost,
				mockmaintenance.MetalMaintenance, kvmv1.MaintenanceUnset)).To(Succeed())
			waitForCondition(ctx, metalHost, kvmv1.ConditionTypeOnboarding,
				metav1.ConditionTrue, kvmv1.ConditionReasonHandover)
			Expect(haService.Enable(ctx, metalHost)).To(Succeed())
			waitForCondition(ctx, metalHost, kvmv1.ConditionTypeOnboarding,
				metav1.ConditionFalse, kvmv1.ConditionReasonSucceeded)
			Expect(maintenanceController.Actions()).To(ContainElements(
				mockmaintenance.Action{Profile: mockmaintenance.MetalMaintenance, Trigger: "set_hypervisor_maintenance_auto"},
				mockmaintenance.Action{Profile: mockmaintenance.MetalMaintenance, Trigger: "set_maintenance_approved"},
				mockmaintenance.Action{Profile: mockmaintenance.MetalMaintenance, Trigger: "unset_maintenance_approved"},
				mockmaintenance.Action{Profile: mockmaintenance.MetalMaintenance, Trigger: "set_hypervisor_maintenance_"},
			))
		})

		It("runs the gardener-update profile", func(ctx SpecContext) {
			createLifecycleNode(ctx, gardenerHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, gardenerHost)
			})
			fake.RegisterHost(gardenerHost)
			onboardHost(ctx, gardenerHost)

			By("marking the node as a Gardener update candidate")
			Expect(maintenanceController.SetCandidateForUpdate(ctx, gardenerHost, true)).To(Succeed())
			Expect(maintenanceController.SetHypervisorMaintenance(ctx, gardenerHost,
				mockmaintenance.GardenerUpdate, kvmv1.MaintenanceAuto)).To(Succeed())
			waitForCondition(ctx, gardenerHost, kvmv1.ConditionTypeOffboarded,
				metav1.ConditionTrue, "Offboarded")

			By("signalling that the node was selected for update")
			Expect(maintenanceController.MarkSelectedForUpdate(ctx, gardenerHost, mockmaintenance.GardenerUpdate)).To(Succeed())
			Eventually(func(g Gomega) {
				node := &corev1.Node{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: gardenerHost}, node)).To(Succeed())
				g.Expect(node.Labels).To(HaveKeyWithValue("node.machine.sapcloud.io/selected-for-update", "true"))
				g.Expect(node.Labels).NotTo(HaveKey("node.machine.sapcloud.io/candidate-for-update"))
			}, 10*time.Second, 200*time.Millisecond).Should(Succeed())
		})

		It("runs the decommission-on-termination profile", func(ctx SpecContext) {
			createLifecycleNode(ctx, decommissionHost)
			DeferCleanup(func(ctx SpecContext) {
				cleanupHost(ctx, decommissionHost)
			})
			fake.RegisterHost(decommissionHost)
			onboardHost(ctx, decommissionHost)

			By("adding the decommission finalizer")
			Expect(maintenanceController.AddDecommissionFinalizer(ctx, decommissionHost)).To(Succeed())
			Eventually(func(g Gomega) {
				node := &corev1.Node{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: decommissionHost}, node)).To(Succeed())
				g.Expect(node.Finalizers).To(ContainElement("cobaltcore.cloud.sap/decommission-hypervisor"))
			}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

			By("marking the node as terminating")
			Expect(maintenanceController.SetHypervisorMaintenance(ctx, decommissionHost,
				mockmaintenance.DecommissionOnTermination, kvmv1.MaintenanceTermination)).To(Succeed())
			Expect(gardenerMock.MarkTerminating(ctx, decommissionHost)).To(Succeed())
			waitForCondition(ctx, decommissionHost, kvmv1.ConditionTypeOffboarded,
				metav1.ConditionTrue, "Offboarded")
		})
	})
}

func onboardHost(ctx SpecContext, name string) {
	waitForHypervisor(ctx, name)
	waitForCondition(ctx, name, kvmv1.ConditionTypeOnboarding,
		metav1.ConditionTrue, kvmv1.ConditionReasonHandover)
	Expect(haService.Enable(ctx, name)).To(Succeed())
	waitForCondition(ctx, name, kvmv1.ConditionTypeHaEnabled,
		metav1.ConditionTrue, kvmv1.ConditionReasonSucceeded)
	waitForCondition(ctx, name, kvmv1.ConditionTypeOnboarding,
		metav1.ConditionFalse, kvmv1.ConditionReasonSucceeded)
}

func createLifecycleNode(ctx SpecContext, name string) {
	Expect(gardenerMock.CreateNode(ctx, name, map[string]string{
		controller.LabelHypervisor:                       "qemu",
		corev1.LabelHostname:                             name,
		corev1.LabelTopologyRegion:                       testRegion,
		corev1.LabelTopologyZone:                         testZone,
		"cobaltcore.cloud.sap/node-hypervisor-lifecycle": "true",
		"worker.garden.sapcloud.io/group":                "integration",
	}, map[string]string{
		"nova.openstack.cloud.sap/aggregates":    "prod-aggregate",
		"nova.openstack.cloud.sap/custom-traits": "CUSTOM_INTEGRATION_TRAIT",
	})).To(Succeed())
}

func waitForHypervisor(ctx SpecContext, name string) {
	Eventually(func(g Gomega) {
		hv := &kvmv1.Hypervisor{}
		g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, hv)).To(Succeed())
		g.Expect(hv.Status.HypervisorID).To(Equal(fake.HypervisorID(name)))
		g.Expect(hv.Status.ServiceID).NotTo(BeEmpty())
		g.Expect(hv.Spec.LifecycleEnabled).To(BeTrue())
	}, 30*time.Second, 200*time.Millisecond).Should(Succeed())
}

func waitForCondition(ctx SpecContext, name, conditionType string, status metav1.ConditionStatus, reason string) {
	Eventually(func(g Gomega) {
		hv := &kvmv1.Hypervisor{}
		g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, hv)).To(Succeed())
		condition := meta.FindStatusCondition(hv.Status.Conditions, conditionType)
		g.Expect(condition).NotTo(BeNil(), "conditions: %#v", hv.Status.Conditions)
		g.Expect(condition.Status).To(Equal(status), "condition: %#v", condition)
		g.Expect(condition.Reason).To(Equal(reason), "condition: %#v", condition)
	}, 90*time.Second, 250*time.Millisecond).Should(Succeed())
}

func getHypervisor(ctx SpecContext, name string) *kvmv1.Hypervisor {
	hv := &kvmv1.Hypervisor{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, hv)).To(Succeed())
	return hv
}

func cleanupHost(ctx SpecContext, name string) {
	// Remove the finalizer first, then the Node, then the Hypervisor. This
	// prevents the Hypervisor controller from recreating anything mid-cleanup.
	Expect(maintenanceController.RemoveDecommissionFinalizer(ctx, name)).To(Succeed())
	node := &corev1.Node{}
	node.Name = name
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, node))).To(Succeed())
	Eventually(func() bool {
		return apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name}, &corev1.Node{}))
	}, 10*time.Second, 100*time.Millisecond).Should(BeTrue())

	hv := &kvmv1.Hypervisor{}
	hv.Name = name
	Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, hv))).To(Succeed())

	Eventually(func(g Gomega) {
		hv := &kvmv1.Hypervisor{}
		hv.Name = name
		ev := &kvmv1.Eviction{}
		ev.Name = name
		node := &corev1.Node{}
		node.Name = name
		deployment := &appsv1.Deployment{}
		deployment.Name = "maint-" + name
		deployment.Namespace = controller.MaintenanceNamespace
		pdb := &policyv1.PodDisruptionBudget{}
		pdb.Name = "maint-" + name
		pdb.Namespace = controller.MaintenanceNamespace
		for _, obj := range []client.Object{hv, ev, node, deployment, pdb} {
			g.Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
		}
		g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name}, &kvmv1.Hypervisor{}))).To(BeTrue())
		g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name}, &kvmv1.Eviction{}))).To(BeTrue())
		g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{Name: name}, &corev1.Node{}))).To(BeTrue())
		g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{
			Name: "maint-" + name, Namespace: controller.MaintenanceNamespace,
		}, &appsv1.Deployment{}))).To(BeTrue())
		g.Expect(apierrors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{
			Name: "maint-" + name, Namespace: controller.MaintenanceNamespace,
		}, &policyv1.PodDisruptionBudget{}))).To(BeTrue())
	}, 30*time.Second, 200*time.Millisecond).Should(Succeed())
}

func aggregateNames(aggregates []kvmv1.Aggregate) []string {
	names := make([]string, 0, len(aggregates))
	for _, aggregate := range aggregates {
		names = append(names, aggregate.Name)
	}
	return names
}

func aggregateUUID(aggregates []kvmv1.Aggregate, name string) string {
	for _, aggregate := range aggregates {
		if aggregate.Name == name {
			return aggregate.UUID
		}
	}
	return ""
}

func fakeOpenStackIsolationSpecs() {
	Describe("fake OpenStack isolation", func() {
		It("has no real cloud configuration", func() {
			fakeEnv := map[string]struct{}{
				"OS_AUTH_URL":             {},
				"OS_USERNAME":             {},
				"OS_PASSWORD":             {},
				"OS_USER_DOMAIN_NAME":     {},
				"OS_PROJECT_NAME":         {},
				"OS_PROJECT_DOMAIN_NAME":  {},
				"OS_IDENTITY_API_VERSION": {},
			}
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if !strings.HasPrefix(key, "OS_") {
					continue
				}
				if _, ok := fakeEnv[key]; ok {
					continue
				}
				Expect(os.Getenv(key)).To(BeEmpty(), key+" must be empty")
			}
			Expect(os.Getenv("OS_AUTH_URL")).To(HavePrefix(fake.URL()))
		})

		It("has a reachable fake Keystone", func() {
			resp, err := http.Get(fake.URL() + "/v3/") //nolint:noctx // local fake
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
		})
	})
}

var _ = mockmaintenance.Action{}
