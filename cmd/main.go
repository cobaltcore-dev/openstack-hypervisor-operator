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

package main

import (
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"os"
	gruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/sapcc/go-api-declarations/bininfo"
	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	ctrlzap "sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	kvmv1 "github.com/cobaltcore-dev/openstack-hypervisor-operator/api/v1"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/aggregates"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/eviction"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/gardenernodelifecycle"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/hypervisor"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/hypervisormaintenance"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/hypervisortaint"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/nodecertificate"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/offboarding"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/onboarding"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/ready"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/traits"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/global"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/logger"

	// +kubebuilder:scaffold:imports

	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(kvmv1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme

	utilruntime.Must(cmapi.AddToScheme(scheme))
}

func main() {
	var version bool
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	var certificateNamespace string
	var certificateIssuerName string
	var certificateInterfaceIncludeRegex string
	var certificateInterfaceExcludeRegex string
	var onboardingTimeout time.Duration

	flag.BoolVar(&version, "version", false,
		"Print the version and exit.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	flag.StringVar(&global.LabelSelector, "label-selector", "", "Label selector to filter watched resources (namely nodes).")

	var agentNamespacesFlag string
	flag.StringVar(&agentNamespacesFlag, "agent-namespaces", "",
		"Comma-separated list of namespaces to search for agent pods (nova-compute, neutron) during offboarding.")

	flag.IntVar(&global.EvictionConcurrency, "eviction-concurrency", 1,
		"Default maximum number of VM migrations to run concurrently while draining a hypervisor. Defaults to 1 (serial).")

	var evictionTraitConcurrencyFlag string
	flag.StringVar(&evictionTraitConcurrencyFlag, "eviction-trait-concurrency", "",
		"Comma-separated TRAIT=N overrides for per-host migration concurrency, e.g. "+
			"CUSTOM_HANA_EXCLUSIVE_HOST=1,CUSTOM_FOO=2. The lowest matching trait limit wins.")

	flag.DurationVar(&onboardingTimeout, "onboarding-timeout", time.Hour,
		"Maximum duration an onboarding attempt may stay in progress before the Node is deleted to trigger replacement. 0 disables the timeout.")

	flag.StringVar(&certificateNamespace, "certificate-namespace", "monsoon3", "The namespace for the certificates. ")
	flag.StringVar(&certificateIssuerName, "certificate-issuer-name", "nova-hypervisor-agents-ca-issuer",
		"Name of the certificate issuer.")
	flag.StringVar(&certificateInterfaceIncludeRegex, "certificate-interface-include-regex", `^vlan_[0-9]+$`,
		"Regular expression matching node interface names from the projectcalico.org/Interfaces annotation "+
			"whose IP addresses are added to the hypervisor certificate. "+
			"An empty expression includes all interfaces.")
	flag.StringVar(&certificateInterfaceExcludeRegex, "certificate-interface-exclude-regex", "",
		"Regular expression matching node interface names whose IP addresses are excluded "+
			"from the hypervisor certificate. Applied after the include expression; "+
			"an empty expression excludes no interfaces.")

	opts := ctrlzap.Options{
		Development:     true,
		TimeEncoder:     zapcore.ISO8601TimeEncoder,
		Encoder:         logger.NewSanitizeReconcileErrorEncoder(zap.NewDevelopmentEncoderConfig()),
		StacktraceLevel: zap.DPanicLevel,
	}

	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	// Handle --version before validating required runtime flags so that
	// `./manager --version` works without providing --agent-namespaces.
	if version {
		fmt.Printf("%s %s (%s/%s) %s\n",
			bininfo.Component(), bininfo.VersionOr("devel"), gruntime.GOOS, gruntime.GOARCH,
			bininfo.CommitOr("edge"))
		os.Exit(0)
	}

	if agentNamespacesFlag != "" {
		// Deduplicate. Without this, repeated entries (e.g. from templated
		// values) would cause redundant pod-list calls and inflate the
		// AgentPodsEvicted condition message with duplicate pod names.
		seen := map[string]struct{}{}
		for ns := range strings.SplitSeq(agentNamespacesFlag, ",") {
			ns = strings.TrimSpace(ns)
			if ns == "" {
				continue
			}
			if _, ok := seen[ns]; ok {
				continue
			}
			seen[ns] = struct{}{}
			global.AgentNamespaces = append(global.AgentNamespaces, ns)
		}
	}

	if len(global.AgentNamespaces) == 0 {
		setupLog.Error(errors.New("--agent-namespaces is required"), "invalid configuration")
		os.Exit(1)
	}

	if global.EvictionConcurrency < 1 {
		setupLog.Error(errors.New("--eviction-concurrency must be >= 1"), "invalid configuration")
		os.Exit(1)
	}

	if onboardingTimeout < 0 {
		setupLog.Error(errors.New("--onboarding-timeout must be >= 0"), "invalid configuration")
		os.Exit(1)
	}

	for entry := range strings.SplitSeq(evictionTraitConcurrencyFlag, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		trait, value, ok := strings.Cut(entry, "=")
		trait = strings.TrimSpace(trait)
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if !ok || trait == "" || err != nil || n < 1 {
			setupLog.Error(errors.New("invalid --eviction-trait-concurrency entry: "+entry),
				"invalid configuration", "expected", "TRAIT=N with N >= 1")
			os.Exit(1)
		}
		global.EvictionTraitConcurrency[trait] = n
	}

	if certificateIssuerName == "" {
		setupLog.Error(errors.New("certificate-issuer-name cannot be empty"), "invalid certificate issuer name")
		os.Exit(1)
	}

	if certificateNamespace == "" {
		setupLog.Error(errors.New("certificate-namespace cannot be empty"), "invalid certificate namespace")
		os.Exit(1)
	}

	ctrl.SetLogger(ctrlzap.New(ctrlzap.UseFlagOptions(&opts)))

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("disabling http/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	webhookServer := webhook.NewServer(webhook.Options{
		TLSOpts: tlsOpts,
	})

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		// TODO(user): TLSOpts is used to allow configuring the TLS config used for the server. If certificates are
		// not provided, self-signed certificates will be generated by default. This option is not recommended for
		// production environments as self-signed certificates do not offer the same level of trust and security
		// as certificates issued by a trusted Certificate Authority (CA). The primary risk is potentially allowing
		// unauthorized access to sensitive metrics data. Consider replacing with CertDir, CertName, and KeyName
		// to provide certificates, ensuring the server communicates using trusted and secure certificates.
		TLSOpts: tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.19.0/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}
	restConfig := ctrl.GetConfigOrDie()
	// This will set the managed field manager to openstack-hypervisor-operator
	restConfig.UserAgent = fmt.Sprintf("%s/%s (%s/%s) %s",
		bininfo.Component(), bininfo.VersionOr("devel"), gruntime.GOOS, gruntime.GOARCH,
		bininfo.CommitOr("edge"))

	leaderElectionID := "4c28796a.cloud.sap"
	// Deployments and PodDisruptionBudgets owned by the maintenance controller
	// always live in kube-system and carry the cobaltcore-maintenance-controller
	// label; restrict the cache to exactly those objects.
	maintenanceSelector, err := labels.Parse(controller.MaintenanceLabelKey)
	if err != nil {
		setupLog.Error(err, "unable to parse maintenance label selector")
		os.Exit(1)
	}
	maintenanceCacheConfig := cache.ByObject{
		Namespaces: map[string]cache.Config{controller.MaintenanceNamespace: {}},
		Label:      maintenanceSelector,
	}
	cacheOptions := cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&appsv1.Deployment{}:            maintenanceCacheConfig,
			&policyv1.PodDisruptionBudget{}: maintenanceCacheConfig,
		},
	}
	if global.LabelSelector != "" {
		setupLog.Info("setting up cache with label selector", "selector", global.LabelSelector)
		selector, err := labels.Parse(global.LabelSelector)
		if err != nil {
			setupLog.Error(err, "unable to parse label selector")
			os.Exit(1)
		}

		cacheOptions.ByObject[&corev1.Node{}] = cache.ByObject{Label: selector}
		cacheOptions.ByObject[&kvmv1.Hypervisor{}] = cache.ByObject{Label: selector}

		h := sha256.New()
		h.Write([]byte(leaderElectionID)) // Seed it with something "unique" to the project
		h.Write([]byte(global.LabelSelector))
		leaderElectionID = fmt.Sprintf("%x.cloud.sap", h.Sum(nil))
	}

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       leaderElectionID,
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,

		// Optionally configure the cache to listen/watch for specific labeled resources only
		Cache: cacheOptions,
		// Pods are listed directly (not cached) to avoid a cluster-wide pod
		// informer — a single large namespace would cause an OOM on startup.
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Pod{}},
			},
		},
	})

	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err = (&hypervisor.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", hypervisor.ControllerName)
		os.Exit(1)
	}

	if err = (&hypervisormaintenance.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", hypervisormaintenance.ControllerName)
		os.Exit(1)
	}

	if err = (&eviction.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", eviction.ControllerName)
		os.Exit(1)
	}

	if err = (&offboarding.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", offboarding.ControllerName)
		os.Exit(1)
	}

	if err = (&onboarding.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", onboarding.ControllerName)
		os.Exit(1)
	}

	if err = (&nodecertificate.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr, certificateNamespace, certificateIssuerName,
		certificateInterfaceIncludeRegex, certificateInterfaceExcludeRegex); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", nodecertificate.ControllerName)
		os.Exit(1)
	}

	if err = (&gardenernodelifecycle.Controller{
		Client:            mgr.GetClient(),
		Scheme:            mgr.GetScheme(),
		OnboardingTimeout: onboardingTimeout,
	}).SetupWithManager(mgr, certificateNamespace); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", gardenernodelifecycle.ControllerName)
		os.Exit(1)
	}

	if err = (&traits.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", traits.ControllerName)
		os.Exit(1)
	}

	if err = (&aggregates.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", aggregates.ControllerName)
		os.Exit(1)
	}

	if err = (&hypervisortaint.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", hypervisortaint.ControllerName)
		os.Exit(1)
	}

	if err = (&ready.Controller{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", ready.ControllerName)
		os.Exit(1)
	}

	// +kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
