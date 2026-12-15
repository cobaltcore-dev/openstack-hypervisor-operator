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

import corev1 "k8s.io/api/core/v1"

// DefaultTransferLabels is the immutable base set of labels transported from
// a Node to its Hypervisor and from a Hypervisor to an Eviction.
var DefaultTransferLabels = []string{
	corev1.LabelHostname,
	"kubernetes.metal.cloud.sap/bb",
	"kubernetes.metal.cloud.sap/cluster",
	"kubernetes.metal.cloud.sap/name",
	"kubernetes.metal.cloud.sap/type",
	"worker.garden.sapcloud.io/group",
	"worker.gardener.cloud/pool",
	corev1.LabelTopologyRegion,
	corev1.LabelTopologyZone,
}

// TransferLabels is the active set of transported label keys. The
// hypervisor.Controller appends keys from global.LabelSelector in
// SetupWithManager; readers must treat it as read-only.
var TransferLabels = append([]string{}, DefaultTransferLabels...)
