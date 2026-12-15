package main

import (
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// Fallback defaults for the operator-editable plugin settings below
// (Settings → Drydocks). Values come from PluginConfig.Settings at
// Init; these constants apply when a setting is unset or invalid.
const (
	defaultAPIBaseURL       = "https://127.0.0.1:8006"
	defaultOperationTimeout = 5 * time.Minute
	defaultIPLookupTimeout  = 2 * time.Minute
	defaultIPPollInterval   = 3 * time.Second
)

// ConnectionSchema: token auth (user@realm!tokenid + secret) is the
// preferred mode; username/password ticket auth is the fallback when
// no token is configured.
var ConnectionSchema = []model.ConnFieldSchema{
	{
		Key:         "baseURL",
		Hint:        "Proxmox VE API base URL, e.g. https://pve.example.com:8006.",
		Label:       "Proxmox API URL",
		Labels:      map[string]string{"en": "Proxmox API URL"},
		Type:        "text",
		Placeholder: defaultAPIBaseURL,
		Default:     defaultAPIBaseURL,
		Required:    true,
	},
	{
		Key:         "tokenId",
		Hint:        "API token ID in user@realm!token form (preferred over username/password).",
		Label:       "API token ID",
		Labels:      map[string]string{"en": "API token ID"},
		Type:        "text",
		Placeholder: "root@pam!harbormaster",
	},
	{
		Key:    "tokenSecret",
		Hint:   "API token secret paired with the token ID.",
		Label:  "API token secret",
		Labels: map[string]string{"en": "API token secret"},
		Type:   "password",
	},
	{
		Key:         "username",
		Hint:        "Proxmox user (user@realm) when not using a token ID.",
		Label:       "Username (ticket auth fallback)",
		Labels:      map[string]string{"en": "Username (ticket auth fallback)"},
		Type:        "text",
		Placeholder: "root@pam",
	},
	{
		Key:    "password",
		Hint:   "Password for the account above (stored write-only, never shown back).",
		Label:  "Password (ticket auth fallback)",
		Labels: map[string]string{"en": "Password (ticket auth fallback)"},
		Type:   "password",
	},
}

// SettingsSchema declares plugin settings editable in
// Settings → Drydocks (delivered via PluginConfig.Settings at Init).
var SettingsSchema = []model.SettingsFieldSchema{
	{
		Key:          "operationTimeoutSeconds",
		Hint:         "Per-operation API timeout in seconds (create/start/stop/delete and status polling). Raise it on slow networks.",
		Label:        "Operation timeout (seconds)",
		Labels:       map[string]string{"en": "Operation timeout (seconds)"},
		Type:         "number",
		Placeholder:  "300",
		Default:      "300",
		Description:  "Per-operation Proxmox API timeout (clone, config, power, delete, task polling).",
		Descriptions: map[string]string{"en": "Per-operation Proxmox API timeout (clone, config, power, delete, task polling)."},
	},
	{
		Key:          "ipLookupTimeoutSeconds",
		Hint:         "How long to wait for the VM IP address to appear after boot, in seconds.",
		Label:        "IP lookup timeout (seconds)",
		Labels:       map[string]string{"en": "IP lookup timeout (seconds)"},
		Type:         "number",
		Placeholder:  "120",
		Default:      "120",
		Description:  "Overall budget for GetVMIP while waiting for the guest agent / cloud-init IP.",
		Descriptions: map[string]string{"en": "Overall budget for GetVMIP while waiting for the guest agent / cloud-init IP."},
	},
	{
		Key:          "ipPollIntervalSeconds",
		Hint:         "Delay between IP address polls while waiting for the VM to report an address, in seconds.",
		Label:        "IP poll interval (seconds)",
		Labels:       map[string]string{"en": "IP poll interval (seconds)"},
		Type:         "number",
		Placeholder:  "3",
		Default:      "3",
		Description:  "Delay between guest-agent IP polls during IP lookup.",
		Descriptions: map[string]string{"en": "Delay between guest-agent IP polls during IP lookup."},
	},
}

// AdditionalSchema declares deployment-wide additional fields.
var AdditionalSchema = []model.AdditionalFieldSchema{
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "nodes",
			Hint:        "Proxmox node names, one per row \u2014 VMs rotate round-robin across them by node number; templates and storage must exist on every listed node.",
			Label:       "Proxmox nodes",
			Labels:      map[string]string{"en": "Proxmox nodes"},
			Type:        "stringlist",
			Placeholder: "Node name, e.g. pve1 — click Add for more",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "nodeControlPlane",
			Hint:        "Pin control-plane VMs to this Proxmox node (overrides the nodes rotation).",
			Label:       "Control-plane nodes",
			Labels:      map[string]string{"en": "Control-plane nodes"},
			Type:        "text",
			Placeholder: "Comma-separated nodes for control-plane VMs (overrides Nodes)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "nodeWorker",
			Hint:        "Pin worker VMs to this Proxmox node (overrides the nodes rotation).",
			Label:       "Worker nodes",
			Labels:      map[string]string{"en": "Worker nodes"},
			Type:        "text",
			Placeholder: "Comma-separated nodes for worker VMs (overrides Nodes)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "nodeLB",
			Hint:        "Pin load-balancer VMs to this Proxmox node (overrides the nodes rotation).",
			Label:       "LB nodes",
			Labels:      map[string]string{"en": "LB nodes"},
			Type:        "text",
			Placeholder: "Comma-separated nodes for LB VMs (overrides Nodes)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "storage",
			Hint:        "Proxmox storage target for VM disks (e.g. local-lvm); must exist on every placement node. A per-disk value overrides it.",
			Label:       "Storage",
			Labels:      map[string]string{"en": "Storage"},
			Type:        "text",
			Placeholder: "local-lvm (clone target / new disks)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "network",
			Hint:        "Default bridge or SDN network for VM NICs when no per-pool network is set.",
			Label:       "Bridge",
			Labels:      map[string]string{"en": "Bridge"},
			Type:        "text",
			Placeholder: "vmbr0 (default bridge for NICs)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "gateway",
			Hint:        "Default gateway IP written into node network configuration.",
			Label:       "Gateway (cloud-init)",
			Labels:      map[string]string{"en": "Gateway (cloud-init)"},
			Type:        "text",
			Placeholder: "Optional default gateway written to ipconfig when a static IP is set",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "maxConcurrentVMOperations",
			Hint:        "How many VM operations this drydock may run in parallel (1 = sequential, safest on small hosts).",
			Label:       "Max concurrent VM operations",
			Labels:      map[string]string{"en": "Max concurrent VM operations"},
			Type:        "number",
			Placeholder: "1",
			Default:     "1",
		},
	},
}

// PerNodeSchema declares per-network/per-disk fields.
var PerNodeSchema = []model.PerNodeFieldSchema{
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "bridge",
			Hint:        "Bridge or SDN vnet for this node's NIC (overrides the deployment network).",
			Label:       "Bridge",
			Labels:      map[string]string{"en": "Bridge"},
			Type:        "text",
			Placeholder: "vmbr0 (overrides the deployment bridge)",
		},
		Target: model.PerNodeTargetNetwork,
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "storage",
			Hint:        "Proxmox storage target for VM disks (e.g. local-lvm); must exist on every placement node. A per-disk value overrides it.",
			Label:       "Storage",
			Labels:      map[string]string{"en": "Storage"},
			Type:        "text",
			Placeholder: "Storage for this disk (overrides the deployment storage)",
		},
		Target: model.PerNodeTargetDisk,
	},
}
