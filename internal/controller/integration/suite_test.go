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
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/labels"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	managerruntime "sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/setup"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/global"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/testenv"

	mockgardener "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/integration/mocks/gardener"
	mockha "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/integration/mocks/kvmhaservice"
	mockmaintenance "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/integration/mocks/maintenancecontroller"
	mockopenstack "github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/integration/mocks/openstack"
)

var (
	k8sClient client.Client
	cfg       *rest.Config
	fake      *mockopenstack.Server

	gardenerMock          *mockgardener.Instance
	haService             *mockha.Instance
	maintenanceController *mockmaintenance.Instance

	suiteTempDir   string
	managerCancel  context.CancelFunc
	managerDone    = make(chan struct{})
	managerErrCh   = make(chan error, 1)
	managerStarted bool
)

var scheme = kruntime.NewScheme()

const (
	certificateNamespace  = "monsoon3"
	certificateIssuerName = "nova-hypervisor-agents-ca-issuer"
)

func init() {
	// The suite must never read a real clouds.yaml or execute OS_PW_CMD.
	// Apply this before any controller setup and before the fake server exists.
	// Unset every OS_* variable, including unknown ones, so an ambient setting
	// cannot change clientconfig behavior.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "OS_") {
			_ = os.Unsetenv(key)
		}
	}
	_ = os.Unsetenv("KVM_HA_SERVICE_URL")

	// Make envtest teardown robust on this workstation. The kube-apiserver can
	// take longer than controller-runtime's 20s default to stop.
	_ = os.Setenv("KUBEBUILDER_CONTROLPLANE_STOP_TIMEOUT", "2m")

	// Mirror the production flags from cmd/main.go.
	global.AgentNamespaces = []string{"kube-system"}
	global.EvictionConcurrency = 1
	global.EvictionTraitConcurrency = map[string]int{}
	global.LabelSelector = ""

	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := kvmv1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	if err := cmapi.AddToScheme(scheme); err != nil {
		panic(err)
	}
}

func TestIntegration(t *testing.T) {
	suiteTempDir = t.TempDir()
	fake = mockopenstack.New()
	defer fake.Close()

	// Explicit fake client configuration. No cloud name or config file is set,
	// so clientconfig cannot fall back to ~/.config/openstack or /etc/openstack.
	t.Setenv("OS_AUTH_URL", fake.URL()+"/v3")
	t.Setenv("OS_USERNAME", "test")
	t.Setenv("OS_PASSWORD", "test-password")
	t.Setenv("OS_USER_DOMAIN_NAME", "cc3test")
	t.Setenv("OS_PROJECT_NAME", "test")
	t.Setenv("OS_PROJECT_DOMAIN_NAME", "cc3test")
	t.Setenv("OS_IDENTITY_API_VERSION", "3")

	kubeconfig := filepath.Join(suiteTempDir, "kubeconfig")
	t.Setenv("KUBECONFIG", kubeconfig)

	testenv.Bind(&k8sClient, &cfg)
	testenv.RunSuiteWithCRDs(t, "integration", []string{certManagerCRDDir(t)},
		kvmv1.AddToScheme, cmapi.AddToScheme)
}

func certManagerCRDDir(t *testing.T) string {
	t.Helper()

	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}",
		"github.com/cert-manager/cert-manager").CombinedOutput()
	if err != nil {
		t.Fatalf("locate cert-manager module: %v: %s", err, out)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		t.Fatal("locate cert-manager module: empty module directory")
	}
	return filepath.Join(dir, "deploy", "crds")
}

var _ = Describe("Integration", Ordered, ContinueOnFailure, func() {
	BeforeAll(func() {
		gardenerMock = mockgardener.New(k8sClient)
		haService = mockha.New(k8sClient)
		maintenanceController = mockmaintenance.New(k8sClient)
		startManager()
	})
	AfterAll(func() {
		Expect(stopManager()).To(Succeed())
	})
	BeforeEach(func() {
		fake.Reset()
		gardenerMock.Reset()
		haService.Reset()
		maintenanceController.Reset()
	})

	hypervisorLifecycleSpecs()
	fakeOpenStackIsolationSpecs()
})

func startManager() {
	ctx, cancel := context.WithCancel(context.Background())
	managerCancel = cancel

	writeKubeconfig()
	restConfig := ctrl.GetConfigOrDie()
	restConfig.UserAgent = fmt.Sprintf("openstack-hypervisor-operator/integration (%s/%s)",
		runtime.GOOS, runtime.GOARCH)

	metricsServerOptions := metricsserver.Options{
		BindAddress:    "127.0.0.1:0",
		SecureServing:  true,
		TLSOpts:        []func(*tls.Config){disableHTTP2},
		FilterProvider: filters.WithAuthenticationAndAuthorization,
	}

	maintenanceSelector, err := labels.Parse(controller.MaintenanceLabelKey)
	Expect(err).NotTo(HaveOccurred())
	maintenanceCacheConfig := cache.ByObject{
		Namespaces: map[string]cache.Config{controller.MaintenanceNamespace: {}},
		Label:      maintenanceSelector,
	}

	healthListener, err := net.Listen("tcp", "127.0.0.1:0")
	Expect(err).NotTo(HaveOccurred())
	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsServerOptions,
		// The suite registers no admission webhooks. Disable the server to
		// avoid claiming a fixed listener on the host.
		WebhookServer:          webhook.NewServer(webhook.Options{Port: -1}),
		HealthProbeBindAddress: "0",
		LeaderElection:         false,
		LeaderElectionID:       "4c28796a.cloud.sap",
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&appsv1.Deployment{}:            maintenanceCacheConfig,
				&policyv1.PodDisruptionBudget{}: maintenanceCacheConfig,
			},
		},
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Pod{}},
			},
		},
	})
	Expect(err).NotTo(HaveOccurred())

	// envtest starts only an apiserver and etcd, so the namespaces used by
	// the maintenance, offboarding, and certificate paths have to be created
	// explicitly.
	for _, namespace := range []string{controller.MaintenanceNamespace, certificateNamespace} {
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(context.Background(),
			&corev1.Namespace{Name: namespace}))).To(Succeed())
	}

	Expect(setup.Controllers(mgr, setup.Options{
		CertificateNamespace:             certificateNamespace,
		CertificateIssuerName:            certificateIssuerName,
		CertificateInterfaceIncludeRegex: `^vlan_[0-9]+$`,
		OnboardingTimeout:                time.Hour,
	})).To(Succeed())
	Expect(gardenerMock.SetupWithManager(mgr)).To(Succeed())
	Expect(haService.SetupWithManager(mgr)).To(Succeed())

	healthHandler := &healthz.Handler{Checks: map[string]healthz.Checker{"healthz": healthz.Ping}}
	readyHandler := &healthz.Handler{Checks: map[string]healthz.Checker{"readyz": healthz.Ping}}
	mux := http.NewServeMux()
	mux.Handle("/healthz", healthHandler)
	mux.Handle("/readyz", readyHandler)
	healthServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	Expect(mgr.Add(&managerruntime.Server{
		Name:     "integration-health-probes",
		Server:   healthServer,
		Listener: healthListener,
	})).To(Succeed())

	go func() {
		defer close(managerDone)
		managerErrCh <- mgr.Start(ctx)
	}()
	managerStarted = true

	Expect(mgr.GetCache().WaitForCacheSync(ctx)).To(BeTrue())
	healthBaseURL := "http://" + healthListener.Addr().String()
	Eventually(func() error { return probeURL(healthBaseURL + "/healthz") },
		20*time.Second, 100*time.Millisecond).Should(Succeed())
	Eventually(func() error { return probeURL(healthBaseURL + "/readyz") },
		20*time.Second, 100*time.Millisecond).Should(Succeed())
}

func stopManager() error {
	if managerCancel == nil {
		return nil
	}
	managerCancel()
	managerCancel = nil
	if !managerStarted {
		return nil
	}
	managerStarted = false
	<-managerDone
	return <-managerErrCh
}

func probeURL(url string) error {
	resp, err := http.Get(url) //nolint:noctx,gosec // fixed loopback readiness probe
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %s", resp.Status)
	}
	return nil
}

func writeKubeconfig() {
	config := clientcmdapi.NewConfig()
	config.Clusters["envtest"] = &clientcmdapi.Cluster{
		Server:                   cfg.Host,
		CertificateAuthorityData: cfg.CAData,
		InsecureSkipTLSVerify:    cfg.Insecure,
		TLSServerName:            cfg.ServerName,
	}
	config.AuthInfos["envtest"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: cfg.CertData,
		ClientKeyData:         cfg.KeyData,
		Token:                 cfg.BearerToken,
		TokenFile:             cfg.BearerTokenFile,
		Username:              cfg.Username,
		Password:              cfg.Password,
	}
	config.Contexts["envtest"] = &clientcmdapi.Context{
		Cluster:  "envtest",
		AuthInfo: "envtest",
	}
	config.CurrentContext = "envtest"

	data, err := clientcmd.Write(*config)
	Expect(err).NotTo(HaveOccurred())

	path := filepath.Join(suiteTempDir, "kubeconfig")
	Expect(os.WriteFile(path, data, 0o600)).To(Succeed())
}

func disableHTTP2(c *tls.Config) {
	c.NextProtos = []string{"http/1.1"}
}
