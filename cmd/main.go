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
	"flag"
	"fmt"
	"os"
	gruntime "runtime"
	"strings"

	"github.com/sapcc/go-api-declarations/bininfo"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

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
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/eviction"
	"github.com/cobaltcore-dev/openstack-hypervisor-operator/internal/controller/ready"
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

type options struct {
	Shared        controller.Shared
	Certificate   controller.CertificateOptions
	Eviction      eviction.Options
	NodeLifecycle controller.NodeLifecycleOptions
}

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)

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

	var cfg options

	opts := ctrlzap.Options{
		Development:     true,
		TimeEncoder:     zapcore.ISO8601TimeEncoder,
		Encoder:         logger.NewSanitizeReconcileErrorEncoder(zap.NewDevelopmentEncoderConfig()),
		StacktraceLevel: zap.DPanicLevel,
	}

	opts.BindFlags(flag.CommandLine)

	rootCmd := &cobra.Command{
		Use:          "manager",
		Version:      bininfo.VersionOr("devel"),
		SilenceUsage: true,
		Run: func(cmd *cobra.Command, args []string) {
			run(cfg, metricsAddr, probeAddr, enableLeaderElection, secureMetrics, enableHTTP2, tlsOpts, opts)
		},
	}

	rootCmd.SetVersionTemplate(fmt.Sprintf("%s %s (%s/%s) %s\n",
		bininfo.Component(), bininfo.VersionOr("devel"), gruntime.GOOS, gruntime.GOARCH,
		bininfo.CommitOr("edge")))

	flags := rootCmd.Flags()
	cfg.Shared.AddFlags(flags)
	cfg.Certificate.AddFlags(flags)
	cfg.Eviction.AddFlags(flags)
	cfg.NodeLifecycle.AddFlags(flags)
	// Import the flags registered on the standard flag set (manager and
	// logging flags) into the command.
	flags.AddGoFlagSet(flag.CommandLine)

	viper.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	viper.AllowEmptyEnv(true)
	viper.AutomaticEnv()
	if err := viper.BindPFlags(flags); err != nil {
		fmt.Fprintf(os.Stderr, "invalid configuration: %v\n", err)
		os.Exit(1)
	}

	// Document each flag's environment variable.
	flags.VisitAll(func(f *pflag.Flag) {
		f.Usage += fmt.Sprintf(" (env %s)", strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_")))
	})

	// Apply environment values to flags not given on the command line.
	rootCmd.PreRun = func(cmd *cobra.Command, args []string) {
		flags.VisitAll(func(f *pflag.Flag) {
			if f.Name == "version" || f.Name == "help" {
				return
			}
			if f.Changed {
				return
			}
			val := viper.GetString(f.Name)
			if val == f.DefValue || (val == "" && f.DefValue == "[]") {
				return
			}
			if err := flags.Set(f.Name, val); err != nil {
				fmt.Fprintf(os.Stderr, "invalid configuration: %v\n", err)
				os.Exit(1)
			}
		})
	}

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// run validates the configuration and runs the controller manager.
func run(cfg options, metricsAddr, probeAddr string, enableLeaderElection, secureMetrics, enableHTTP2 bool, tlsOpts []func(*tls.Config), opts ctrlzap.Options) {
	ctrl.SetLogger(ctrlzap.New(ctrlzap.UseFlagOptions(&opts)))

	if err := cfg.Shared.Validate(); err != nil {
		setupLog.Error(err, "invalid configuration")
		os.Exit(1)
	}

	if err := cfg.Eviction.Validate(); err != nil {
		setupLog.Error(err, "invalid configuration")
		os.Exit(1)
	}

	if err := cfg.Certificate.Validate(); err != nil {
		setupLog.Error(err, "invalid configuration")
		os.Exit(1)
	}

	if err := cfg.NodeLifecycle.Validate(); err != nil {
		setupLog.Error(err, "invalid configuration")
		os.Exit(1)
	}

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
	if cfg.Shared.LabelSelector != "" {
		setupLog.Info("setting up cache with label selector", "selector", cfg.Shared.LabelSelector)
		selector, err := labels.Parse(cfg.Shared.LabelSelector)
		if err != nil {
			setupLog.Error(err, "unable to parse label selector")
			os.Exit(1)
		}

		cacheOptions.ByObject[&corev1.Node{}] = cache.ByObject{Label: selector}
		cacheOptions.ByObject[&kvmv1.Hypervisor{}] = cache.ByObject{Label: selector}

		h := sha256.New()
		h.Write([]byte(leaderElectionID)) // Seed it with something "unique" to the project
		h.Write([]byte(cfg.Shared.LabelSelector))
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

	if err = (&controller.HypervisorController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr, cfg.Shared); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Hypervisor")
		os.Exit(1)
	}

	if err = (&controller.HypervisorMaintenanceController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", controller.HypervisorMaintenanceControllerName)
		os.Exit(1)
	}

	if err = (&eviction.EvictionReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr, cfg.Eviction); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Eviction")
		os.Exit(1)
	}

	if err = (&controller.HypervisorOffboardingReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "HypervisorOffboarding")
		os.Exit(1)
	}

	if err = (&controller.OnboardingController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Onboarding")
		os.Exit(1)
	}

	if err = (&controller.NodeCertificateController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr, cfg.Certificate); err != nil {
		setupLog.Error(err, "unable to create controller", "certificate", "NodeCertificate")
		os.Exit(1)
	}

	if err = (&controller.GardenerNodeLifecycleController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr, cfg.Certificate.Namespace, cfg.NodeLifecycle); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Maintenance")
		os.Exit(1)
	}

	if err = (&controller.TraitsController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Traits")
		os.Exit(1)
	}

	if err = (&controller.AggregatesController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Aggregates")
		os.Exit(1)
	}

	if err = (&controller.HypervisorTaintController{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", controller.HypervisorTaintControllerName)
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
