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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	fakeHypervisorUUIDNamespace = "408adaa7-5ff0-4740-b8c8-c46f79f09080"
	fakeToken                   = "integration-token"
	fakeProjectID               = "integration-project-id"
)

type fakeAggregate struct {
	ID       int
	Name     string
	UUID     string
	Metadata map[string]string
	Hosts    []string
}

type fakeServer struct {
	ID                 string
	Name               string
	Status             string
	TaskState          string
	PowerState         int
	HypervisorHostname string
	LaunchedAt         time.Time
	Fault              string
}

type Server struct {
	server *httptest.Server
	url    string

	mu sync.Mutex

	hypervisorID      string
	hostname          string
	serviceID         string
	serviceState      string
	serviceStatus     string
	serviceForcedDown bool
	serviceDeleted    bool

	aggregates map[int]*fakeAggregate

	traits       []string
	rpGeneration int
	rpDeleted    bool
	allocations  map[string]map[string]any
	usages       map[string]int

	servers        map[string]*fakeServer
	nextServer     int
	createdServers int

	images   []map[string]any
	networks []map[string]any
	volumes  []map[string]any
}

func New() *Server {
	f := &Server{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", f.handle)
	f.server = httptest.NewServer(mux)
	f.url = f.server.URL
	f.Reset()
	return f
}

func (f *Server) URL() string {
	return f.url
}

func (f *Server) Close() {
	f.server.Close()
}

func (f *Server) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.hypervisorID = ""
	f.hostname = ""
	f.serviceID = ""
	f.serviceState = "up"
	f.serviceStatus = "enabled"
	f.serviceForcedDown = false
	f.serviceDeleted = false

	f.aggregates = map[int]*fakeAggregate{
		1: {ID: 1, Name: "test-az", UUID: "az-uuid-1", Metadata: map[string]string{}},
		2: {ID: 2, Name: "tenant_filter_tests", UUID: "test-agg-uuid-2", Metadata: map[string]string{}},
		3: {ID: 3, Name: "prod-aggregate", UUID: "prod-uuid-3", Metadata: map[string]string{}},
	}

	f.traits = []string{"HW_CPU_X86_VMX"}
	f.rpGeneration = 1
	f.rpDeleted = false
	f.allocations = map[string]map[string]any{}
	f.usages = map[string]int{}

	f.servers = map[string]*fakeServer{}
	f.nextServer = 1
	f.createdServers = 0

	f.images = []map[string]any{{
		"id":               "1bea47ed-f6a9-463b-b423-14b9cca9ad27",
		"name":             "cirros-kvm",
		"status":           "active",
		"visibility":       "public",
		"container_format": "bare",
		"disk_format":      "qcow2",
		"min_disk":         0,
		"min_ram":          0,
		"protected":        false,
		"tags":             []string{},
		"created_at":       "2014-11-07T17:07:06Z",
		"updated_at":       "2014-11-07T17:19:09Z",
		"size":             13167616,
	}}
	f.networks = []map[string]any{{
		"id":             "network-id",
		"name":           "net1",
		"status":         "ACTIVE",
		"shared":         false,
		"admin_state_up": true,
		"subnets":        []string{},
		"tenant_id":      fakeProjectID,
		"project_id":     fakeProjectID,
	}}
	f.volumes = []map[string]any{}
}

// RegisterHost initializes the fake Nova/Placement identity for a node.
func (f *Server) RegisterHost(hostname string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	short, _, _ := strings.Cut(hostname, ".")
	id := uuid.NewSHA1(uuid.MustParse(fakeHypervisorUUIDNamespace), []byte(short)).String() //nolint:forbidigo // UUIDv5 matches production.
	f.hypervisorID = id
	f.hostname = hostname
	if f.serviceID == "" {
		f.serviceID = "service-" + short
	}
	f.rpDeleted = false
	for _, agg := range f.aggregates {
		agg.Hosts = slices.DeleteFunc(agg.Hosts, func(host string) bool {
			return host == hostname
		})
	}
}

// RestoreHost simulates the agent re-registering the Nova service and
// Placement resource provider after maintenance.
func (f *Server) RestoreHost(hostname string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hostname = hostname
	f.serviceDeleted = false
	f.serviceStatus = "enabled"
	f.serviceForcedDown = false
	f.rpDeleted = false
}

func (f *Server) HypervisorID(hostname string) string {
	short, _, _ := strings.Cut(hostname, ".")
	return uuid.NewSHA1(uuid.MustParse(fakeHypervisorUUIDNamespace), []byte(short)).String() //nolint:forbidigo // UUIDv5 matches production.
}

func (f *Server) ServiceID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.serviceID
}

func (f *Server) ServiceDeleted() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.serviceDeleted
}

func (f *Server) ResourceProviderDeleted() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rpDeleted
}

func (f *Server) ServiceStatus() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.serviceStatus
}

func (f *Server) AggregatesFor(hostname string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for _, agg := range f.aggregates {
		if slices.Contains(agg.Hosts, hostname) {
			names = append(names, agg.Name)
		}
	}
	slices.Sort(names)
	return names
}

func (f *Server) Servers() []fakeServer {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]fakeServer, 0, len(f.servers))
	for _, s := range f.servers {
		out = append(out, *s)
	}
	return out
}

func (f *Server) CreatedServerCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.createdServers
}

func (f *Server) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && (path == "/" || path == "/v3" || path == "/v3/"):
		f.json(w, http.StatusOK, map[string]any{
			"versions": map[string]any{
				"values": []map[string]any{{
					"id":     "v3.14",
					"status": "stable",
					"links": []map[string]any{{
						"rel":  "self",
						"href": f.url + "/v3/",
					}},
				}},
			},
		})
	case r.Method == http.MethodPost && path == "/v3/auth/tokens":
		f.handleToken(w, r)
	case strings.HasPrefix(path, "/compute/"):
		f.handleCompute(w, r, strings.TrimPrefix(path, "/compute"))
	case strings.HasPrefix(path, "/image/"):
		f.handleImage(w, r, strings.TrimPrefix(path, "/image"))
	case strings.HasPrefix(path, "/network/"):
		f.handleNetwork(w, r, strings.TrimPrefix(path, "/network"))
	case strings.HasPrefix(path, "/volumev3/"):
		f.handleVolume(w, r, strings.TrimPrefix(path, "/volumev3"))
	case strings.HasPrefix(path, "/placement/"):
		f.handlePlacement(w, r, strings.TrimPrefix(path, "/placement"))
	default:
		f.fail(w, r)
	}
}

func (f *Server) handleToken(w http.ResponseWriter, _ *http.Request) {
	catalog := func(serviceType, name, endpoint string) map[string]any {
		return map[string]any{
			"id":   "catalog-" + serviceType,
			"type": serviceType,
			"name": name,
			"endpoints": []map[string]any{{
				"id":        "endpoint-" + serviceType,
				"interface": "public",
				"region":    "test-region",
				"region_id": "test-region",
				"url":       endpoint,
			}},
		}
	}
	w.Header().Set("X-Subject-Token", fakeToken)
	f.json(w, http.StatusCreated, map[string]any{
		"token": map[string]any{
			"expires_at": time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000000Z"),
			"catalog": []map[string]any{
				catalog("compute", "nova", f.url+"/compute/"),
				catalog("image", "glance", f.url+"/image/"),
				catalog("network", "neutron", f.url+"/network/"),
				catalog("volumev3", "cinder", f.url+"/volumev3/"),
				catalog("placement", "placement", f.url+"/placement/"),
			},
			"project": map[string]any{
				"id":   fakeProjectID,
				"name": "test",
				"domain": map[string]any{
					"id":   "default",
					"name": "cc3test",
				},
			},
			"user": map[string]any{
				"id":   "user-id",
				"name": "test",
				"domain": map[string]any{
					"id":   "default",
					"name": "cc3test",
				},
			},
		},
	})
}

func (f *Server) handleCompute(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case r.Method == http.MethodGet && path == "/os-hypervisors/detail":
		f.json(w, http.StatusOK, map[string]any{"hypervisors": []any{f.hypervisorJSON()}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/os-hypervisors/"):
		id := strings.TrimPrefix(path, "/os-hypervisors/")
		if id != f.hypervisorID || f.hypervisorID == "" {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{"hypervisor": f.hypervisorJSON()})
	case r.Method == http.MethodGet && path == "/os-migrations":
		f.json(w, http.StatusOK, map[string]any{"migrations": []any{}})
	case r.Method == http.MethodGet && path == "/flavors/detail":
		f.json(w, http.StatusOK, map[string]any{"flavors": []map[string]any{{
			"id":                         "1",
			"name":                       "c_k_c2_m2_v2",
			"ram":                        2048,
			"disk":                       0,
			"vcpus":                      2,
			"swap":                       "",
			"OS-FLV-DISABLED:disabled":   false,
			"os-flavor-access:is_public": true,
		}}})
	case r.Method == http.MethodPut && strings.HasPrefix(path, "/os-services/"):
		id := strings.TrimPrefix(path, "/os-services/")
		if id != f.serviceID || f.serviceDeleted {
			f.notFound(w)
			return
		}
		var body map[string]any
		f.decode(r, &body)
		if status, ok := body["status"].(string); ok {
			f.serviceStatus = status
		}
		if forcedDown, ok := body["forced_down"].(bool); ok {
			f.serviceForcedDown = forcedDown
		}
		f.json(w, http.StatusOK, map[string]any{"service": f.serviceJSON()})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/os-services/"):
		id := strings.TrimPrefix(path, "/os-services/")
		if id != f.serviceID || f.serviceDeleted {
			f.notFound(w)
			return
		}
		f.serviceDeleted = true
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && path == "/os-aggregates":
		f.json(w, http.StatusOK, map[string]any{"aggregates": f.aggregateList()})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/os-aggregates/") && strings.HasSuffix(path, "/action"):
		f.handleAggregateAction(w, r, path)
	case r.Method == http.MethodGet && path == "/servers/detail":
		f.handleListServers(w, r, true)
	case r.Method == http.MethodGet && path == "/servers":
		f.handleListServers(w, r, false)
	case r.Method == http.MethodPost && path == "/servers":
		f.handleCreateServer(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/servers/") && !strings.HasSuffix(path, "/action"):
		id := strings.TrimPrefix(path, "/servers/")
		s, ok := f.servers[id]
		if !ok {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{"server": f.serverJSON(s)})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/servers/") && strings.Contains(path, "/migrations/"):
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/servers/"):
		id := strings.TrimPrefix(path, "/servers/")
		if _, ok := f.servers[id]; !ok {
			f.notFound(w)
			return
		}
		delete(f.servers, id)
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/servers/") && strings.HasSuffix(path, "/action"):
		f.handleServerAction(w, r, path)
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/servers/") && strings.Contains(path, "/migrations/"):
		w.WriteHeader(http.StatusAccepted)
	default:
		f.fail(w, r)
	}
}

func (f *Server) hypervisorJSON() map[string]any {
	servers := make([]map[string]any, 0)
	for _, s := range f.servers {
		servers = append(servers, map[string]any{
			"name": s.Name,
			"uuid": s.ID,
		})
	}
	status := f.serviceStatus
	return map[string]any{
		"id":                  f.hypervisorID,
		"hypervisor_hostname": f.hostname,
		"hypervisor_type":     "QEMU",
		"hypervisor_version":  8000000,
		"host_ip":             "192.0.2.10",
		"state":               f.serviceState,
		"status":              status,
		"memory_mb":           65536,
		"memory_mb_used":      0,
		"local_gb":            1000,
		"local_gb_used":       0,
		"vcpus":               32,
		"vcpus_used":          0,
		"running_vms":         len(f.servers),
		"service": map[string]any{
			"id":              f.serviceID,
			"host":            f.hostname,
			"disabled_reason": "",
		},
		"servers": servers,
	}
}

func (f *Server) serviceJSON() map[string]any {
	return map[string]any{
		"id":              f.serviceID,
		"binary":          "nova-compute",
		"host":            f.hostname,
		"state":           f.serviceState,
		"status":          f.serviceStatus,
		"forced_down":     f.serviceForcedDown,
		"disabled_reason": "",
		"updated_at":      time.Now().UTC().Format("2006-01-02T15:04:05.000000"),
		"zone":            "test-az",
	}
}

func (f *Server) aggregateList() []map[string]any {
	ids := make([]int, 0, len(f.aggregates))
	for id := range f.aggregates {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		agg := f.aggregates[id]
		hosts := append([]string(nil), agg.Hosts...)
		slices.Sort(hosts)
		out = append(out, map[string]any{
			"id":                agg.ID,
			"name":              agg.Name,
			"uuid":              agg.UUID,
			"hosts":             hosts,
			"metadata":          agg.Metadata,
			"availability_zone": nil,
			"deleted":           false,
		})
	}
	return out
}

func (f *Server) handleAggregateAction(w http.ResponseWriter, r *http.Request, path string) {
	var id int
	_, err := fmt.Sscanf(strings.TrimSuffix(strings.TrimPrefix(path, "/os-aggregates/"), "/action"), "%d", &id)
	if err != nil {
		f.fail(w, r)
		return
	}
	agg, ok := f.aggregates[id]
	if !ok {
		f.notFound(w)
		return
	}
	var body map[string]map[string]string
	f.decode(r, &body)
	if add, ok := body["add_host"]; ok {
		if !slices.Contains(agg.Hosts, add["host"]) {
			agg.Hosts = append(agg.Hosts, add["host"])
		}
	}
	if remove, ok := body["remove_host"]; ok {
		agg.Hosts = slices.DeleteFunc(agg.Hosts, func(host string) bool { return host == remove["host"] })
	}
	f.json(w, http.StatusOK, map[string]any{"aggregate": map[string]any{
		"id":       agg.ID,
		"name":     agg.Name,
		"uuid":     agg.UUID,
		"hosts":    agg.Hosts,
		"metadata": agg.Metadata,
	}})
}

func (f *Server) handleListServers(w http.ResponseWriter, r *http.Request, detail bool) {
	nameFilter := r.URL.Query().Get("name")
	out := make([]map[string]any, 0, len(f.servers))
	ids := make([]string, 0, len(f.servers))
	for id := range f.servers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		s := f.servers[id]
		if nameFilter != "" && !strings.Contains(s.Name, nameFilter) {
			continue
		}
		out = append(out, f.serverJSON(s))
	}
	body := map[string]any{"servers": out}
	if detail {
		body["servers_links"] = []any{}
	}
	f.json(w, http.StatusOK, body)
}

func (f *Server) handleCreateServer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Server struct {
			Name string `json:"name"`
		} `json:"server"`
	}
	f.decode(r, &body)
	id := fmt.Sprintf("server-%d", f.nextServer)
	f.nextServer++
	s := &fakeServer{
		ID:                 id,
		Name:               body.Server.Name,
		Status:             "ACTIVE",
		PowerState:         1,
		HypervisorHostname: f.hostname,
		LaunchedAt:         time.Now().UTC(),
	}
	f.servers[id] = s
	f.createdServers++
	f.json(w, http.StatusOK, map[string]any{"server": f.serverJSON(s)})
}

func (f *Server) handleServerAction(w http.ResponseWriter, r *http.Request, path string) {
	id := strings.TrimSuffix(strings.TrimPrefix(path, "/servers/"), "/action")
	s, ok := f.servers[id]
	if !ok {
		f.notFound(w)
		return
	}
	var body map[string]json.RawMessage
	f.decode(r, &body)
	if _, ok := body["os-getConsoleOutput"]; ok {
		f.json(w, http.StatusOK, map[string]any{
			"output": fmt.Sprintf("fake console output\n%s\n", s.Name),
		})
		return
	}
	if _, ok := body["os-migrateLive"]; ok {
		delete(f.servers, id)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if _, ok := body["migrate"]; ok {
		delete(f.servers, id)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	f.fail(w, r)
}

func (f *Server) serverJSON(s *fakeServer) map[string]any {
	return map[string]any{
		"id":                                  s.ID,
		"name":                                s.Name,
		"status":                              s.Status,
		"tenant_id":                           fakeProjectID,
		"user_id":                             "user-id",
		"OS-EXT-SRV-ATTR:host":                s.HypervisorHostname,
		"OS-EXT-SRV-ATTR:hypervisor_hostname": s.HypervisorHostname,
		"OS-EXT-STS:task_state":               s.TaskState,
		"OS-EXT-STS:power_state":              s.PowerState,
		"OS-SRV-USG:launched_at":              s.LaunchedAt.Format("2006-01-02T15:04:05.000000"),
		"fault": map[string]any{
			"message": s.Fault,
			"code":    0,
		},
		"flavor": map[string]any{"id": "1"},
		"image":  map[string]any{"id": "1bea47ed-f6a9-463b-b423-14b9cca9ad27"},
	}
}

func (f *Server) handleImage(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method == http.MethodGet && path == "/v2/images" {
		name := r.URL.Query().Get("name")
		images := f.images
		if name != "" {
			images = nil
			for _, image := range f.images {
				if image["name"] == name {
					images = append(images, image)
				}
			}
		}
		f.json(w, http.StatusOK, map[string]any{"images": images})
		return
	}
	f.fail(w, r)
}

func (f *Server) handleNetwork(w http.ResponseWriter, r *http.Request, path string) {
	if r.Method == http.MethodGet && path == "/v2.0/networks" {
		f.json(w, http.StatusOK, map[string]any{"networks": f.networks})
		return
	}
	f.fail(w, r)
}

func (f *Server) handleVolume(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case r.Method == http.MethodGet && path == "/volumes/detail":
		f.json(w, http.StatusOK, map[string]any{"volumes": f.volumes})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/volumes/"):
		id := strings.TrimPrefix(path, "/volumes/")
		for i, v := range f.volumes {
			if v["id"] == id {
				f.volumes = append(f.volumes[:i], f.volumes[i+1:]...)
				break
			}
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		f.fail(w, r)
	}
}

func (f *Server) handlePlacement(w http.ResponseWriter, r *http.Request, path string) {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/resource_providers/") && strings.HasSuffix(path, "/traits"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/resource_providers/"), "/traits")
		if id != f.hypervisorID || f.rpDeleted {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{
			"resource_provider_generation": f.rpGeneration,
			"traits":                       f.traits,
		})
	case r.Method == http.MethodPut && strings.HasPrefix(path, "/resource_providers/") && strings.HasSuffix(path, "/traits"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/resource_providers/"), "/traits")
		if id != f.hypervisorID || f.rpDeleted {
			f.notFound(w)
			return
		}
		var body struct {
			Traits                     []string `json:"traits"`
			ResourceProviderGeneration int      `json:"resource_provider_generation"`
		}
		f.decode(r, &body)
		if body.ResourceProviderGeneration != f.rpGeneration {
			f.json(w, http.StatusConflict, map[string]any{"errors": []any{map[string]any{"status": 409, "title": "Conflict"}}})
			return
		}
		f.traits = append([]string(nil), body.Traits...)
		slices.Sort(f.traits)
		f.rpGeneration++
		f.json(w, http.StatusOK, map[string]any{
			"resource_provider_generation": f.rpGeneration,
			"traits":                       f.traits,
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/resource_providers/") && strings.HasSuffix(path, "/usages"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/resource_providers/"), "/usages")
		if id != f.hypervisorID || f.rpDeleted {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{
			"resource_provider_generation": f.rpGeneration,
			"usages":                       f.usages,
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/resource_providers/") && strings.HasSuffix(path, "/allocations"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/resource_providers/"), "/allocations")
		if id != f.hypervisorID || f.rpDeleted {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{
			"resource_provider_generation": f.rpGeneration,
			"allocations":                  f.allocations,
		})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/resource_providers/"):
		id := strings.TrimPrefix(path, "/resource_providers/")
		if id != f.hypervisorID || f.rpDeleted {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{
			"uuid": f.hypervisorID,
			"name": f.hypervisorID,
		})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/resource_providers/"):
		id := strings.TrimPrefix(path, "/resource_providers/")
		if id != f.hypervisorID || f.rpDeleted {
			f.notFound(w)
			return
		}
		f.rpDeleted = true
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/allocations/"):
		consumer := strings.TrimPrefix(path, "/allocations/")
		alloc, ok := f.allocations[consumer]
		if !ok {
			f.notFound(w)
			return
		}
		f.json(w, http.StatusOK, map[string]any{
			"allocations":         alloc,
			"consumer_generation": 0,
		})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/allocations/"):
		consumer := strings.TrimPrefix(path, "/allocations/")
		delete(f.allocations, consumer)
		w.WriteHeader(http.StatusNoContent)
	default:
		f.fail(w, r)
	}
}

func (f *Server) decode(r *http.Request, v any) {
	defer r.Body.Close()
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		panic(fmt.Sprintf("decode %s %s: %v", r.Method, r.URL.Path, err))
	}
}

func (f *Server) json(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		panic(err)
	}
}

func (f *Server) notFound(w http.ResponseWriter) {
	f.json(w, http.StatusNotFound, map[string]any{
		"itemNotFound": map[string]any{
			"message": "Resource not found",
			"code":    404,
		},
	})
}

func (f *Server) fail(w http.ResponseWriter, r *http.Request) {
	// Do not call Gomega from the HTTP handler goroutine. The test assertion
	// for unhandled requests is that the controller returns an error.
	w.Header().Set("X-Fake-Unhandled", "true")
	f.json(w, http.StatusNotImplemented, map[string]any{
		"error": map[string]any{
			"method": r.Method,
			"path":   r.URL.Path,
			"query":  r.URL.RawQuery,
		},
	})
}
