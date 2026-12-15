package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

var errVMNotFound = errors.New("vm not found")

// --- Multi-node placement ---
//
// Nodes distribute round-robin across the configured PVE nodes by
// node number (worker-01→pve1, worker-02→pve2, …, wrapping), with
// per-pool overrides. Mirrors the vSphere drydock's datacenter
// placement; CreateVMArgs carries no explicit role, so the pool is
// inferred from the generated node name.

func splitCommaList(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ",") {
		v := strings.TrimSpace(part)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func roleFromVMName(name string) string {
	switch {
	case strings.Contains(name, "-control-plane-"):
		return "controlPlane"
	case strings.Contains(name, "-lb-"):
		return "lb"
	case strings.Contains(name, "-worker-"):
		return "worker"
	default:
		return ""
	}
}

func nodeIndexFromName(name string) int {
	base := name
	if i := strings.Index(base, "."); i >= 0 {
		base = base[:i]
	}
	parts := strings.Split(base, "-")
	n, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil || n < 1 {
		return 0
	}
	return n - 1
}

func pickRoundRobin(list []string, idx int) string {
	if len(list) == 0 {
		return ""
	}
	if idx < 0 {
		idx = 0
	}
	return list[idx%len(list)]
}

// nodesForRole resolves the PVE node list for a pool: per-pool
// override (nodeControlPlane/nodeWorker/nodeLB) → deployment-wide
// `nodes` → ["pve"].
func (c *ProxmoxClient) nodesForRole(role string) []string {
	perPool := map[string]string{
		"controlPlane": c.additional["nodeControlPlane"],
		"worker":       c.additional["nodeWorker"],
		"lb":           c.additional["nodeLB"],
	}
	if v := splitCommaList(perPool[role]); len(v) > 0 {
		return v
	}
	if v := splitCommaList(c.additional["nodes"]); len(v) > 0 {
		return v
	}
	return []string{"pve"}
}

// nodeForVM picks the PVE node for a NEW VM (round-robin by number).
func (c *ProxmoxClient) nodeForVM(vmName string) string {
	return pickRoundRobin(c.nodesForRole(roleFromVMName(vmName)), nodeIndexFromName(vmName))
}

// candidateNodesForVM lists every node an existing VM could live on:
// the VM's own pool list first (assigned node), then the other
// pools' lists and the legacy node — de-duplicated.
func (c *ProxmoxClient) candidateNodesForVM(vmName string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ns []string) {
		for _, n := range ns {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	add(c.nodesForRole(roleFromVMName(vmName)))
	for _, role := range []string{"controlPlane", "worker", "lb", ""} {
		add(c.nodesForRole(role))
	}
	return out
}

// findVMByNameAcross searches every candidate node for the VM.
func (c *ProxmoxClient) findVMByNameAcross(ctx context.Context, name string) (*pveVM, string, error) {
	for _, node := range c.candidateNodesForVM(name) {
		vm, err := c.findVMByName(ctx, node, name)
		if err == nil {
			return vm, node, nil
		}
		if !errors.Is(err, errVMNotFound) {
			return nil, node, err
		}
	}
	return nil, "", errVMNotFound
}

type pveVM struct {
	VMID     int    `json:"vmid"`
	Name     string `json:"name"`
	Status   string `json:"status"` // running|stopped|paused
	Template int    `json:"template"`
}

func (c *ProxmoxClient) nodePathFor(node string, format string, args ...any) string {
	return fmt.Sprintf("/nodes/%s"+format, append([]any{url.PathEscape(node)}, args...)...)
}

func (c *ProxmoxClient) listVMs(ctx context.Context, node string) ([]pveVM, error) {
	var vms []pveVM
	if err := c.do(ctx, http.MethodGet, c.nodePathFor(node, "/qemu?full=1"), nil, &vms); err != nil {
		return nil, err
	}
	return vms, nil
}

// findVMByName resolves a non-template VM by exact name on one node.
func (c *ProxmoxClient) findVMByName(ctx context.Context, node string, name string) (*pveVM, error) {
	vms, err := c.listVMs(ctx, node)
	if err != nil {
		return nil, err
	}
	for i := range vms {
		if vms[i].Name == name && vms[i].Template == 0 {
			return &vms[i], nil
		}
	}
	return nil, errVMNotFound
}

// findTemplate resolves cfg.Template (numeric VMID or template name).
func (c *ProxmoxClient) findTemplate(ctx context.Context, node string, template string) (int, error) {
	template = strings.TrimSpace(template)
	if template == "" {
		return 0, fmt.Errorf("no template given (set the deploy template to a template VM name or VMID)")
	}
	if id, err := strconv.Atoi(template); err == nil {
		return id, nil
	}
	vms, err := c.listVMs(ctx, node)
	if err != nil {
		return 0, err
	}
	for _, v := range vms {
		if v.Name == template && v.Template == 1 {
			return v.VMID, nil
		}
	}
	return 0, fmt.Errorf("template VM %q not found on node %s", template, node)
}

func (c *ProxmoxClient) nextVMID(ctx context.Context) (int, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, "/cluster/nextid", nil, &raw); err != nil {
		return 0, err
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strconv.Atoi(s)
	}
	return 0, fmt.Errorf("unexpected nextid response: %s", raw)
}

func (c *ProxmoxClient) vmConfig(ctx context.Context, node string, vmid int) (map[string]string, error) {
	var cfg map[string]string
	if err := c.do(ctx, http.MethodGet, c.nodePathFor(node, "/qemu/%d/config", vmid), nil, &cfg); err != nil {
		return nil, err
	}
	if cfg == nil {
		cfg = map[string]string{}
	}
	return cfg, nil
}

func (c *ProxmoxClient) storageFor(disk *model.Disk) string {
	if disk != nil {
		if s := strings.TrimSpace(disk.DiskConfig["storage"]); s != "" {
			return s
		}
	}
	if s := strings.TrimSpace(c.additional["storage"]); s != "" {
		return s
	}
	return "local-lvm"
}

var diskKeyRe = regexp.MustCompile(`^(scsi|virtio|ide|sata)(\d+)$`)
var diskSizeRe = regexp.MustCompile(`size=(\d+(?:\.\d+)?)G`)

// ensureDisks grows existing disks and adds missing ones (virtio
// slots past the template's disk) to match cfg.Disks.
func (c *ProxmoxClient) ensureDisks(ctx context.Context, node string, vmid int, disks []model.Disk) error {
	if len(disks) == 0 {
		return nil
	}
	cfg, err := c.vmConfig(ctx, node, vmid)
	if err != nil {
		return err
	}
	type diskRef struct {
		key  string
		size int
	}
	var existing []diskRef
	usedSlots := map[string]bool{}
	for key, val := range cfg {
		m := diskKeyRe.FindStringSubmatch(key)
		if m == nil {
			continue
		}
		usedSlots[key] = true
		size := 0
		if sm := diskSizeRe.FindStringSubmatch(val); sm != nil {
			if f, ferr := strconv.ParseFloat(sm[1], 64); ferr == nil {
				size = int(f)
			}
		}
		existing = append(existing, diskRef{key: key, size: size})
	}
	sort.Slice(existing, func(i, j int) bool { return existing[i].key < existing[j].key })

	for i, want := range disks {
		if i < len(existing) {
			if want.SizeGB > existing[i].size {
				form := url.Values{}
				form.Set("disk", existing[i].key)
				form.Set("size", fmt.Sprintf("%dG", want.SizeGB))
				if err := c.do(ctx, http.MethodPost, c.nodePathFor(node, "/qemu/%d/resize", vmid), form, nil); err != nil {
					return fmt.Errorf("resize disk %s on VM %d: %w", existing[i].key, vmid, err)
				}
				slog.Info("resized disk", "vmid", vmid, "disk", existing[i].key, "sizeGB", want.SizeGB)
			}
			continue
		}
		// Add a new disk on the next free virtio slot.
		slot := 1
		for usedSlots[fmt.Sprintf("virtio%d", slot)] {
			slot++
		}
		key := fmt.Sprintf("virtio%d", slot)
		usedSlots[key] = true
		form := url.Values{}
		form.Set(key, fmt.Sprintf("%s:%d", c.storageFor(&disks[i]), want.SizeGB))
		if err := c.do(ctx, http.MethodPut, c.nodePathFor(node, "/qemu/%d/config", vmid), form, nil); err != nil {
			return fmt.Errorf("attach disk %s on VM %d: %w", key, vmid, err)
		}
		slog.Info("attached disk", "vmid", vmid, "disk", key, "sizeGB", want.SizeGB)
	}
	return nil
}

// applyConfig writes name/cores/memory/networks/cloud-init IP for a VM.
func (c *ProxmoxClient) applyConfig(ctx context.Context, node string, vmid int, cfg model.CreateVMArgs) error {
	form := url.Values{}
	form.Set("name", cfg.Name)
	if cfg.CPU > 0 {
		form.Set("cores", strconv.Itoa(cfg.CPU))
	}
	if cfg.RAM > 0 {
		form.Set("memory", strconv.Itoa(cfg.RAM))
	}
	defaultBridge := strings.TrimSpace(c.additional["network"])
	if defaultBridge == "" {
		defaultBridge = "vmbr0"
	}
	gateway := strings.TrimSpace(c.additional["gateway"])
	for i, net := range cfg.Networks {
		bridge := strings.TrimSpace(net.NetworkConfig["bridge"])
		if bridge == "" {
			bridge = defaultBridge
		}
		form.Set(fmt.Sprintf("net%d", i), fmt.Sprintf("virtio,bridge=%s", bridge))
		if ip := strings.TrimSpace(net.IP); ip != "" {
			ipcfg := "ip=" + ip + "/24"
			if gateway != "" {
				ipcfg += ",gw=" + gateway
			}
			form.Set(fmt.Sprintf("ipconfig%d", i), ipcfg)
		}
	}
	if len(cfg.Networks) == 0 {
		form.Set("net0", fmt.Sprintf("virtio,bridge=%s", defaultBridge))
	}
	return c.do(ctx, http.MethodPut, c.nodePathFor(node, "/qemu/%d/config", vmid), form, nil)
}

func (c *ProxmoxClient) vmStatus(ctx context.Context, node string, vmid int) (string, error) {
	var st struct {
		Status string `json:"status"`
	}
	if err := c.do(ctx, http.MethodGet, c.nodePathFor(node, "/qemu/%d/status/current", vmid), nil, &st); err != nil {
		return "", err
	}
	return st.Status, nil
}

func (c *ProxmoxClient) vmAction(ctx context.Context, node string, vmid int, action string) error {
	var upid string
	return c.do(ctx, http.MethodPost, c.nodePathFor(node, "/qemu/%d/status/%s", vmid, action), url.Values{}, &upid)
}

func (c *ProxmoxClient) startVM(ctx context.Context, node string, vmid int) error {
	status, err := c.vmStatus(ctx, node, vmid)
	if err != nil {
		return err
	}
	if status == "running" {
		return nil
	}
	return c.vmAction(ctx, node, vmid, "start")
}

func (c *ProxmoxClient) stopVMHard(ctx context.Context, node string, vmid int) error {
	status, err := c.vmStatus(ctx, node, vmid)
	if err != nil {
		return err
	}
	if status != "running" && status != "paused" {
		return nil
	}
	if err := c.vmAction(ctx, node, vmid, "stop"); err != nil {
		return err
	}
	// Best-effort wait until stopped.
	for i := 0; i < 30; i++ {
		st, serr := c.vmStatus(ctx, node, vmid)
		if serr == nil && st == "stopped" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("VM %d did not stop", vmid)
}

func (c *ProxmoxClient) deleteVMByID(ctx context.Context, node string, vmid int) error {
	if err := c.stopVMHard(ctx, node, vmid); err != nil {
		return err
	}
	var upid string
	if err := c.do(ctx, http.MethodDelete, c.nodePathFor(node, "/qemu/%d", vmid), nil, &upid); err != nil {
		return err
	}
	return c.waitTask(ctx, node, upid)
}

func (c *ProxmoxClient) CreateVM(cfg model.CreateVMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()

	existing, existingNode, err := c.findVMByNameAcross(ctx, cfg.Name)
	if err != nil && !errors.Is(err, errVMNotFound) {
		return fmt.Errorf("looking up VM %q: %w", cfg.Name, err)
	}
	if existing != nil {
		if !cfg.Force {
			slog.Info("VM already exists and force=false, resuming it", "cluster", cfg.ClusterName, "name", cfg.Name, "vmid", existing.VMID, "node", existingNode)
			if err := c.applyConfig(ctx, existingNode, existing.VMID, cfg); err != nil {
				return fmt.Errorf("reconciling existing VM %d config: %w", existing.VMID, err)
			}
			if err := c.ensureDisks(ctx, existingNode, existing.VMID, cfg.Disks); err != nil {
				return err
			}
			return c.startVM(ctx, existingNode, existing.VMID)
		}
		if err := c.deleteVMByID(ctx, existingNode, existing.VMID); err != nil {
			return fmt.Errorf("deleting existing VM %q for recreate: %w", cfg.Name, err)
		}
	}

	// Placement: round-robin across the pool's PVE nodes by node
	// number. The template must exist on the target node (PVE clones
	// are node-local).
	node := c.nodeForVM(cfg.Name)
	slog.Info("placing VM", "cluster", cfg.ClusterName, "name", cfg.Name, "node", node)
	templateID, err := c.findTemplate(ctx, node, cfg.Template)
	if err != nil {
		return err
	}
	newID, err := c.nextVMID(ctx)
	if err != nil {
		return fmt.Errorf("allocating VMID: %w", err)
	}
	form := url.Values{}
	form.Set("newid", strconv.Itoa(newID))
	form.Set("name", cfg.Name)
	form.Set("full", "1")
	if storage := c.storageFor(nil); storage != "" {
		form.Set("storage", storage)
	}
	var upid string
	slog.Info("cloning template VM", "template", cfg.Template, "templateId", templateID, "newId", newID, "name", cfg.Name, "node", node)
	if err := c.do(ctx, http.MethodPost, c.nodePathFor(node, "/qemu/%d/clone", templateID), form, &upid); err != nil {
		return fmt.Errorf("cloning template %d: %w", templateID, err)
	}
	if err := c.waitTask(ctx, node, upid); err != nil {
		return fmt.Errorf("clone task: %w", err)
	}
	if err := c.applyConfig(ctx, node, newID, cfg); err != nil {
		return fmt.Errorf("configuring VM %d: %w", newID, err)
	}
	if err := c.ensureDisks(ctx, node, newID, cfg.Disks); err != nil {
		return err
	}
	if err := c.startVM(ctx, node, newID); err != nil {
		return fmt.Errorf("starting VM %d: %w", newID, err)
	}
	slog.Info("VM created and started", "cluster", cfg.ClusterName, "name", cfg.Name, "vmid", newID)
	return nil
}

func (c *ProxmoxClient) DeleteVM(cfg model.DeleteVMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, node, err := c.findVMByNameAcross(ctx, cfg.Name)
	if err != nil {
		if errors.Is(err, errVMNotFound) {
			slog.Debug("VM not found, skipping deletion", "cluster", cfg.ClusterName, "name", cfg.Name)
			return nil
		}
		return fmt.Errorf("looking up VM %q: %w", cfg.Name, err)
	}
	if err := c.deleteVMByID(ctx, node, vm.VMID); err != nil {
		return fmt.Errorf("deleting VM %q (vmid %d): %w", cfg.Name, vm.VMID, err)
	}
	slog.Info("deleted VM", "cluster", cfg.ClusterName, "name", cfg.Name, "vmid", vm.VMID, "node", node)
	return nil
}

var ipInConfigRe = regexp.MustCompile(`ip=(\d{1,3}(?:\.\d{1,3}){3})`)

func (c *ProxmoxClient) GetVMIP(cfg model.VMArgs) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.ipTimeout())
	defer cancel()
	vm, node, err := c.findVMByNameAcross(ctx, cfg.Name)
	if err != nil {
		return "", err
	}
	for {
		ip, err := c.agentIP(ctx, node, vm.VMID)
		if err == nil && ip != "" {
			return ip, nil
		}
		// Fallback: static cloud-init IP from ipconfig0.
		if vmCfg, cerr := c.vmConfig(ctx, node, vm.VMID); cerr == nil {
			if m := ipInConfigRe.FindStringSubmatch(vmCfg["ipconfig0"]); m != nil {
				return m[1], nil
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("timed out waiting for an IP for VM %q (guest agent unavailable and no static ipconfig)", cfg.Name)
		case <-time.After(c.pollInterval()):
		}
	}
}

func (c *ProxmoxClient) agentIP(ctx context.Context, node string, vmid int) (string, error) {
	var resp struct {
		Result []struct {
			Name        string `json:"name"`
			IPAddresses []struct {
				IPAddress     string `json:"ip-address"`
				IPAddressType string `json:"ip-address-type"`
			} `json:"ip-addresses"`
		} `json:"result"`
	}
	if err := c.do(ctx, http.MethodGet, c.nodePathFor(node, "/qemu/%d/agent/network-get-interfaces", vmid), nil, &resp); err != nil {
		return "", err
	}
	for _, iface := range resp.Result {
		for _, addr := range iface.IPAddresses {
			if addr.IPAddressType == "ipv4" && addr.IPAddress != "" && !strings.HasPrefix(addr.IPAddress, "127.") {
				return addr.IPAddress, nil
			}
		}
	}
	return "", nil
}

func (c *ProxmoxClient) StartVM(cfg model.VMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, node, err := c.findVMByNameAcross(ctx, cfg.Name)
	if err != nil {
		return err
	}
	return c.startVM(ctx, node, vm.VMID)
}

func (c *ProxmoxClient) StopVM(cfg model.VMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, node, err := c.findVMByNameAcross(ctx, cfg.Name)
	if err != nil {
		return err
	}
	status, err := c.vmStatus(ctx, node, vm.VMID)
	if err != nil {
		return err
	}
	if status != "running" {
		return nil
	}
	// Graceful shutdown first (60s), hard stop as fallback.
	form := url.Values{}
	form.Set("timeout", "60")
	if err := c.do(ctx, http.MethodPost, c.nodePathFor(node, "/qemu/%d/status/shutdown", vm.VMID), form, nil); err != nil {
		slog.Warn("graceful shutdown failed, falling back to stop", "vm", cfg.Name, "error", err)
		return c.vmAction(ctx, node, vm.VMID, "stop")
	}
	return nil
}

func (c *ProxmoxClient) GetVMPowerState(cfg model.VMArgs) (model.PowerState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, node, err := c.findVMByNameAcross(ctx, cfg.Name)
	if err != nil {
		return model.PowerStateUnknown, err
	}
	status, err := c.vmStatus(ctx, node, vm.VMID)
	if err != nil {
		return model.PowerStateUnknown, err
	}
	switch status {
	case "running":
		return model.PowerStateOn, nil
	case "stopped", "paused":
		return model.PowerStateOff, nil
	default:
		return model.PowerStateUnknown, nil
	}
}
