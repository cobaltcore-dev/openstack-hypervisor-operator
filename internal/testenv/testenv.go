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

// Package testenv provides the shared envtest bootstrap for controller suites.
package testenv

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	k8sclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
)

var (
	// Client is the client connected to the started test API server.
	Client k8sclient.Client
	// Config is the rest config of the started test API server.
	Config *rest.Config
	// Scheme is the scheme the client and the test API server use.
	Scheme *kruntime.Scheme
)

var (
	testEnv     *envtest.Environment
	boundClient *k8sclient.Client
	boundConfig **rest.Config
)

// Bind makes RunSuite copy the started client and config into the suite's
// package-level variables. Call it before RunSuite.
//
//nolint:gocritic // Both arguments are output parameters.
func Bind(client *k8sclient.Client, config **rest.Config) {
	boundClient = client
	boundConfig = config
}

// RunSuite starts envtest, runs the Ginkgo suite, and stops it. addToScheme
// registers any schemes the package's objects need beyond client-go's.
func RunSuite(t *testing.T, name string, addToScheme ...func(*kruntime.Scheme) error) {
	RunSuiteWithCRDs(t, name, nil, addToScheme...)
}

// RunSuiteWithCRDs is RunSuite with additional CRD directories to install.
func RunSuiteWithCRDs(t *testing.T, name string, crdPaths []string, addToScheme ...func(*kruntime.Scheme) error) {
	RegisterFailHandler(Fail)
	BeforeSuite(func() { start(crdPaths, addToScheme...) })
	AfterSuite(stop)
	RunSpecs(t, name)
}

func start(extraCRDPaths []string, addToScheme ...func(*kruntime.Scheme) error) {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))

	root, err := moduleRoot()
	Expect(err).NotTo(HaveOccurred())

	crdPaths := append([]string{
		filepath.Join(root, "charts", "openstack-hypervisor-operator", "crds"),
	}, extraCRDPaths...)

	By("bootstrapping test environment")
	testEnv = &envtest.Environment{
		CRDDirectoryPaths:     crdPaths,
		ErrorIfCRDPathMissing: true,

		// Only used when KUBEBUILDER_ASSETS is not set (for example when
		// running the test directly instead of via `make test`).
		BinaryAssetsDirectory: filepath.Join(root, "bin", "k8s",
			fmt.Sprintf("1.31.0-%s-%s", goruntime.GOOS, goruntime.GOARCH)),
	}

	Config, err = testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(Config).NotTo(BeNil())

	Scheme = scheme.Scheme
	for _, add := range addToScheme {
		Expect(add(Scheme)).To(Succeed())
	}

	Client, err = k8sclient.New(Config, k8sclient.Options{Scheme: Scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(Client).NotTo(BeNil())

	if boundClient != nil {
		*boundClient = Client
	}
	if boundConfig != nil {
		*boundConfig = Config
	}
}

func stop() {
	if testEnv == nil {
		return
	}
	By("tearing down the test environment")
	Expect(testEnv.Stop()).To(Succeed())
}

// moduleRoot returns the module root directory. It walks up from this source
// file first. Under -trimpath the recorded source path is module-relative, so
// it falls back to walking up from the working directory, which is the package
// directory when go test runs.
func moduleRoot() (string, error) {
	var callerErr error
	if _, file, _, ok := goruntime.Caller(0); ok {
		root, err := findModuleRoot(filepath.Dir(file))
		if err == nil {
			return root, nil
		}
		callerErr = fmt.Errorf("walk from runtime.Caller path %s: %w", file, err)
	} else {
		callerErr = errors.New("runtime.Caller did not return a file path")
	}

	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("locate module root: %w; working directory: getwd: %w", callerErr, err)
	}

	root, err := findModuleRoot(wd)
	if err == nil {
		return root, nil
	}
	return "", fmt.Errorf("locate module root: %w; walk from working directory %s: %w", callerErr, wd, err)
}

func findModuleRoot(start string) (string, error) {
	dir := start
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod found in %s or any parent directory", start)
		}
		dir = parent
	}
}
