# Proxmox VE Drydock

<a href="#contributors"><img src="https://img.shields.io/badge/all_contributors-0-orange.svg?style=flat-square" alt="All Contributors"></a>

Provisions Kubernetes nodes as QEMU virtual machines on a **Proxmox VE** host via the PVE REST API: full clone from a template VM, cloud-init networking, extra disks, power control.

## Installation via HarborMaster CLI

Install this drydock into HarborMaster from its GitHub release
(SHA-256-verified) with one command:

```bash
harbormaster drydock install goharbormaster/drydock-proxmox
# or by bare name via the plugin index (latest release):
harbormaster drydock install proxmox
```

Requires the `drydocks:manage` permission on the HarborMaster server.
Afterwards the plugin appears in the Drydocks view with its connection
settings. Building from source is covered below.

## Prerequisites

1. A Proxmox VE node (8.x recommended) reachable over HTTPS (default `https://<host>:8006`).
2. A **template VM** (cloud-init image converted to a template, e.g. Ubuntu cloud image with `qemu-guest-agent` installed) — its name or VMID is the deploy form's template. The guest agent is strongly recommended: without it, IP discovery falls back to a static `ipconfig` address only.
3. API access for the configured user/token with permissions on the target node/storage: `VM.Clone`, `VM.Config.*`, `VM.PowerMgmt`, `VM.Allocate`, `Datastore.AllocateSpace` (a dedicated ACL role or `PVEAdmin` on the node/path works).

## Connection fields

Token auth (preferred) — create via Datacenter → Permissions → API Tokens:

| Field | Required | Description |
|---|---|---|
| `baseURL` | no | PVE API URL (default `https://127.0.0.1:8006`) |
| `tokenId` | with secret | e.g. `root@pam!harbormaster` |
| `tokenSecret` | with tokenId | Token secret UUID |

Ticket auth (fallback, when no token is set): `username` + `password` (e.g. `root@pam`). Tickets are cached per plugin process and refreshed once on HTTP 401.

## Additional fields

| Field | Default | Description |
|---|---|---|
| `nodes` (list field) | `pve` | Proxmox node names, one per row (Add button) — VMs are distributed **round-robin** across them by node number (worker-01→pve1, worker-02→pve2, …) in clusters |
| `nodeControlPlane` / `nodeWorker` / `nodeLB` | `nodes` | Per-pool node lists (comma-separated, round-robin) overriding `nodes` — pools can live on different cluster nodes |
| `storage` | `local-lvm` | Clone target storage and storage for new disks |
| `network` | `vmbr0` | Default bridge for VM NICs |
| `gateway` | — | Default gateway written to cloud-init `ipconfig` when a node has a static desired IP |
| `maxConcurrentVMOperations` | `1` | Host-level cap on parallel VM operations |

Per-node fields: `bridge` (per-NIC bridge override) and `storage` (per-disk storage override).

**Multi-node placement:** the template must exist **on the target node** under the same name/VMID in each node used (PVE clones are node-local; VMIDs are cluster-global). Bridges/storage are resolved on the target node (same names expected per node). Existing VMs are found across all configured nodes for resume/power/delete operations.

## Plugin settings (Settings → Drydocks)

`operationTimeoutSeconds` (300), `ipLookupTimeoutSeconds` (120), `ipPollIntervalSeconds` (3).

## How HarborMaster mapping works

- **Template** (deploy form) = template VM name or VMID → full clone (`full=1`) to a fresh VMID from `/cluster/nextid`, then clone task completion is awaited.
- **CPU/RAM** → `cores`/`memory` config.
- **Networks** → `net<N>: virtio,bridge=<bridge>`; a desired node IP becomes cloud-init `ipconfig<N>: ip=<ip>/24[,gw=<gateway>]` (no desired IP = template default, usually DHCP).
- **Disks** → existing template disks are resized up when the request is larger; additional disks are attached as new `virtio<N>` disks (`<storage>:<sizeGB>`) on free slots.
- **GetVMIP** polls the QEMU guest agent (`network-get-interfaces`, first non-loopback IPv4), falling back to the static `ipconfig0` address.
- **VIP:** the control-plane VIP is handled by kube-vip inside the cluster (as with other drydocks); assign the VIP address on the bridge network as usual.
- **Power:** start/stop via the QEMU status endpoints (graceful `shutdown` with hard-`stop` fallback); delete stops the VM first, then deletes it and awaits the task.

## Build & install

Built by `cmd/tools/buildplugins` into `plugins/drydocks/<os>/<arch>/proxmox.hdp` (+ this README as `proxmox.md`) like every in-tree plugin, or upload the binary in the Drydocks view / `harbormaster drydock install`.


## Contributors

<!-- ALL-CONTRIBUTORS-LIST:START - Do not remove or modify this section -->
<!-- prettier-ignore-start -->
<!-- markdownlint-disable -->
<!-- markdownlint-restore -->
<!-- prettier-ignore-end -->

<!-- ALL-CONTRIBUTORS-LIST:END -->

This project follows the [all-contributors](https://github.com/all-contributors/all-contributors) specification. Contributions of any kind welcome!
