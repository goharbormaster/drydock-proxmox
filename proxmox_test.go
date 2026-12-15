package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// fakePVE is a minimal in-memory Proxmox VE API.
type fakePVE struct {
	mu         sync.Mutex
	vms        map[int]*fakeVM
	nextID     int
	lastClone  map[string]string
	cloneNodes []string
	lastCfg    map[string]string
	resized    map[string]string
}

type fakeVM struct {
	id     int
	name   string
	node   string // "" = visible on every node (seeded template)
	tmpl   bool
	status string
	config map[string]string
}

func newFakePVE() *fakePVE {
	return &fakePVE{
		nextID:  101,
		resized: map[string]string{},
		vms: map[int]*fakeVM{
			9000: {id: 9000, name: "ubuntu-template", tmpl: true, status: "stopped",
				config: map[string]string{"scsi0": "local-lvm:vm-9000-disk-0,size=32G", "cores": "1", "memory": "512"}},
		},
	}
}

// vmIDFromPath extracts the numeric VMID segment following "qemu".
func vmIDFromPath(path string) int {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, seg := range parts {
		if seg == "qemu" && i+1 < len(parts) {
			id, _ := strconv.Atoi(parts[i+1])
			return id
		}
	}
	return 0
}

func writeData(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (f *fakePVE) handler() http.Handler {
	parseForm := func(r *http.Request) map[string]string {
		_ = r.ParseForm()
		out := map[string]string{}
		for k, v := range r.Form {
			if len(v) > 0 {
				out[k] = v[0]
			}
		}
		return out
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()

		if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "PVEAPIToken=") {
			http.Error(w, `{"data":null,"message":"no auth"}`, http.StatusUnauthorized)
			return
		}
		path := r.URL.Path
		pathNode := ""
		if parts := strings.Split(strings.Trim(path, "/"), "/"); len(parts) >= 2 && parts[0] == "nodes" {
			pathNode = parts[1]
		}
		switch {
		case path == "/cluster/nextid":
			writeData(w, strconv.Itoa(f.nextID))
		case strings.HasSuffix(path, "/qemu") && r.Method == http.MethodGet:
			var list []map[string]any
			for _, vm := range f.vms {
				if vm.node != "" && vm.node != pathNode {
					continue
				}
				tmpl := 0
				if vm.tmpl {
					tmpl = 1
				}
				list = append(list, map[string]any{"vmid": vm.id, "name": vm.name, "status": vm.status, "template": tmpl})
			}
			writeData(w, list)
		case strings.Contains(path, "/clone"):
			// /nodes/pve/qemu/{id}/clone
			tmplID := vmIDFromPath(path)
			form := parseForm(r)
			f.lastClone = form
			f.cloneNodes = append(f.cloneNodes, pathNode)
			newID, _ := strconv.Atoi(form["newid"])
			src := f.vms[tmplID]
			cfg := map[string]string{}
			for k, v := range src.config {
				cfg[k] = v
			}
			f.vms[newID] = &fakeVM{id: newID, name: form["name"], node: pathNode, status: "stopped", config: cfg}
			f.nextID++
			writeData(w, "UPID:pve:clone:new:"+strconv.Itoa(newID))
		case strings.Contains(path, "/tasks/"):
			writeData(w, map[string]any{"status": "stopped", "exitstatus": "OK"})
		case strings.Contains(path, "/agent/network-get-interfaces"):
			id := vmIDFromPath(path)
			vm := f.vms[id]
			if vm == nil || vm.status != "running" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"data":null,"message":"QEMU guest agent is not running"}`))
				return
			}
			writeData(w, map[string]any{"result": []map[string]any{
				{"name": "lo", "ip-addresses": []map[string]any{{"ip-address": "127.0.0.1", "ip-address-type": "ipv4"}}},
				{"name": "eth0", "ip-addresses": []map[string]any{{"ip-address": "10.0.0.5", "ip-address-type": "ipv4"}}},
			}})
		case strings.Contains(path, "/resize"):
			form := parseForm(r)
			f.resized[form["disk"]] = form["size"]
			writeData(w, "UPID:pve:resize")
		case strings.Contains(path, "/status/current"):
			id := vmIDFromPath(path)
			writeData(w, map[string]any{"status": f.vms[id].status})
		case strings.Contains(path, "/status/"):
			id := vmIDFromPath(path)
			vm := f.vms[id]
			action := path[strings.LastIndex(path, "/")+1:]
			switch action {
			case "start":
				vm.status = "running"
			case "stop", "shutdown":
				vm.status = "stopped"
			}
			writeData(w, "UPID:pve:"+action)
		case strings.Contains(path, "/config") && r.Method == http.MethodGet:
			id := vmIDFromPath(path)
			writeData(w, f.vms[id].config)
		case strings.Contains(path, "/config") && (r.Method == http.MethodPut || r.Method == http.MethodPost):
			id := vmIDFromPath(path)
			form := parseForm(r)
			f.lastCfg = form
			for k, v := range form {
				f.vms[id].config[k] = v
			}
			writeData(w, nil)
		case strings.Contains(path, "/qemu/") && r.Method == http.MethodDelete:
			parts := strings.Split(strings.Trim(path, "/"), "/")
			var id int
			fmt.Sscan(parts[len(parts)-1], &id)
			delete(f.vms, id)
			writeData(w, "UPID:pve:delete")
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"data":null,"message":"not implemented: ` + r.Method + " " + path + `"}`))
		}
	})
}

func TestProxmoxCreateIPPowerDelete(t *testing.T) {
	fake := newFakePVE()
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c := &ProxmoxClient{}
	if err := c.Init(model.PluginConfig{Conn: map[string]string{
		"baseURL":     ts.URL,
		"tokenId":     "root@pam!harbormaster",
		"tokenSecret": "test-secret",
	}}); err != nil {
		t.Fatal(err)
	}
	// Speed up polling loops.
	c.ipPollInterval = 10 * time.Millisecond

	create := model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "demo", Name: "demo-worker-01"},
		CPU:      2,
		RAM:      4096,
		Template: "ubuntu-template",
		Disks:    []model.Disk{{SizeGB: 40}, {SizeGB: 50}},
		Networks: []model.Network{{IP: "10.0.0.5", NetworkConfig: map[string]string{"bridge": "vmbr1"}}},
	}
	if err := c.CreateVM(create); err != nil {
		t.Fatal(err)
	}
	if fake.lastClone["name"] != "demo-worker-01" || fake.lastClone["full"] != "1" {
		t.Fatalf("clone form = %v", fake.lastClone)
	}
	vm := fake.vms[101]
	if vm == nil {
		t.Fatal("cloned VM 101 missing")
	}
	if vm.config["cores"] != "2" || vm.config["memory"] != "4096" {
		t.Fatalf("config cores/memory = %v", vm.config)
	}
	if got := vm.config["net0"]; !strings.Contains(got, "bridge=vmbr1") {
		t.Fatalf("net0 = %q, want bridge=vmbr1", got)
	}
	if got := vm.config["ipconfig0"]; !strings.Contains(got, "ip=10.0.0.5/24") {
		t.Fatalf("ipconfig0 = %q, want static ip", got)
	}
	// Second disk resized/attached: existing scsi0 resized to 40G if
	// smaller, plus a new virtio disk for the 50G disk.
	if fake.resized["scsi0"] != "40G" {
		t.Fatalf("resized = %v, want scsi0=40G", fake.resized)
	}
	foundExtra := false
	for k, v := range vm.config {
		if strings.HasPrefix(k, "virtio") && strings.Contains(v, "local-lvm:50") {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatalf("extra disk not attached: %v", vm.config)
	}
	if vm.status != "running" {
		t.Fatalf("vm status = %q, want running", vm.status)
	}

	ip, err := c.GetVMIP(create.VMArgs)
	if err != nil || ip != "10.0.0.5" {
		t.Fatalf("GetVMIP = %q, %v", ip, err)
	}

	if err := c.StopVM(create.VMArgs); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.GetVMPowerState(create.VMArgs); st != model.PowerStateOff {
		t.Fatalf("after stop power = %q", st)
	}
	if err := c.StartVM(create.VMArgs); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteVM(model.DeleteVMArgs{VMArgs: create.VMArgs}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.findVMByNameAcross(context.Background(), create.Name); err == nil {
		t.Fatal("VM should be gone after delete")
	}
}

// Nodes distribute round-robin across the configured PVE nodes by
// node number: pve1, pve2, pve3, pve1, …
func TestProxmoxMultiNodeRoundRobin(t *testing.T) {
	fake := newFakePVE()
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()

	c := &ProxmoxClient{}
	if err := c.Init(model.PluginConfig{
		Conn: map[string]string{
			"baseURL":     ts.URL,
			"tokenId":     "root@pam!harbormaster",
			"tokenSecret": "test-secret",
		},
		Additional: map[string]string{"nodes": "pve1, pve2, pve3"},
	}); err != nil {
		t.Fatal(err)
	}
	c.ipPollInterval = 10 * time.Millisecond

	names := []string{
		"demo-worker-01.k8s.local",
		"demo-worker-02.k8s.local",
		"demo-worker-03.k8s.local",
		"demo-worker-04.k8s.local",
	}
	for _, name := range names {
		create := model.CreateVMArgs{
			VMArgs:   model.VMArgs{ClusterName: "demo", Name: name},
			CPU:      1,
			RAM:      2048,
			Template: "ubuntu-template",
		}
		if err := c.CreateVM(create); err != nil {
			t.Fatalf("CreateVM %s: %v", name, err)
		}
	}
	wantNodes := []string{"pve1", "pve2", "pve3", "pve1"}
	if len(fake.cloneNodes) != len(wantNodes) {
		t.Fatalf("cloneNodes = %v, want %v", fake.cloneNodes, wantNodes)
	}
	for i := range wantNodes {
		if fake.cloneNodes[i] != wantNodes[i] {
			t.Errorf("clone %d node = %q, want %q (all: %v)", i, fake.cloneNodes[i], wantNodes[i], fake.cloneNodes)
		}
	}
	// Existing-VM operations resolve across nodes.
	ip, err := c.GetVMIP(model.VMArgs{ClusterName: "demo", Name: names[2]})
	if err != nil || ip != "10.0.0.5" {
		t.Fatalf("GetVMIP worker-03 = %q, %v", ip, err)
	}
	if err := c.DeleteVM(model.DeleteVMArgs{VMArgs: model.VMArgs{ClusterName: "demo", Name: names[1]}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.findVMByNameAcross(context.Background(), names[1]); err == nil {
		t.Fatal("worker-02 should be gone after delete")
	}
}
