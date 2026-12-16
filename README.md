# vSphere Drydock

<a href="#contributors"><img src="https://img.shields.io/badge/all_contributors-0-orange.svg?style=flat-square" alt="All Contributors"></a>

Provisions Kubernetes nodes as VMware vSphere virtual machines via the vCenter/ESXi API (govmomi): clone from a template VM, reconfigure CPU/memory/NICs/disks, power control, guest-IP discovery via VMware Tools.

The deploy form's **template** is a template VM's name or inventory path; clones land powered off, get reconfigured, then powered on.

## Installation via HarborMaster CLI

Install this drydock into HarborMaster from its GitHub release
(SHA-256-verified) with one command:

```bash
harbormaster drydock install goharbormaster/drydock-vsphere
# or by bare name via the plugin index (latest release):
harbormaster drydock install vsphere
```

Requires the `drydocks:manage` permission on the HarborMaster server.
Afterwards the plugin appears in the Drydocks view with its connection
settings. Building from source is covered below.

## Prerequisites

1. A reachable vCenter Server (or a standalone ESXi host) API endpoint (`https://<host>/sdk`).
2. A user with permissions to clone VMs, reconfigure hardware, and power operations in the target datacenter/folder.
3. A **template VM** in the datacenter (converted via “Convert to Template”), ideally with VMware Tools installed — IP discovery depends on it.
4. A datastore reachable from the template (clones inherit the template's datastore unless overridden).

## Connection fields

| Field | Required | Description |
|---|---|---|
| `baseURL` | yes | API endpoint, e.g. `https://vcenter.local/sdk` (userinfo may be embedded) |
| `username` | with baseURL without userinfo | e.g. `administrator@vsphere.local` |
| `password` | with username | Password (write-only in the API) |
| `insecureSkipVerify` | no | `true` for self-signed lab certificates |

## Additional fields

| Field | Default | Description |
|---|---|---|
| `datacenters` (list field) | default datacenter | Datacenter names, one per row (Add button) — nodes are distributed **round-robin** across them by node number (worker-01→DC1, worker-02→DC2, worker-03→DC3, worker-04→DC1, …) for all pools |
| `folder` | datacenter VM folder | Inventory path of the target VM folder (resolved in each node's datacenter) |
| `datastore` | first datastore in the node's datacenter | Clone target / new-disk datastore (resolved in each node's datacenter) |
| `networks` (list field) | — | Network names rotated round-robin across nodes, resolved inside each node's datacenter |
| `network` | — | Single port group / distributed switch network for NICs (per-node `network` overrides; comma lists there also rotate) |
| `maxConcurrentVMOperations` | `1` | Host-level cap on parallel VM operations |

Per-node field: `network` (port group for this NIC — comma-separated list rotates round-robin by node number).

**Multi-datacenter placement:** the template must exist **in the node's own datacenter** under the same name in each datacenter used (vSphere clones stay within a datacenter). Template names with inventory paths (`DC1/Templates/golden`) are resolved within the target datacenter. Existing VMs are found across all configured datacenters for resume/power/delete operations.

## Plugin settings (Settings → Drydocks)

`operationTimeoutSeconds` (300), `ipLookupTimeoutSeconds` (120), `ipPollIntervalSeconds` (3).

## Behavior & limitations

- **CreateVM** clones the template (full clone spec, powered off), applies CPU/memory, replaces NICs with the configured networks (when any network is configured; otherwise template NICs are kept), attaches extra disks as new virtual disks on the first SCSI controller, then powers on. Re-running without `force` resumes an existing VM (reconfigures only when powered off, then powers on); `force` destroys and recreates.
- **Root disk** is the template's disk — resize it in the template if root size matters; additional disks (index ≥ 1) are created at the requested size on the configured datastore.
- **GetVMIP** waits for VMware Tools to report a guest IPv4 (`WaitForIP`); without Tools the lookup times out and the deploy fails at IP resolution — install open-vm-tools in the template.
- **StopVM** tries a graceful guest shutdown first, then hard power-off.
- **VIP:** handled by kube-vip inside the cluster, as with other drydocks.

## Build & install

Built by `cmd/tools/buildplugins` into `plugins/drydocks/<os>/<arch>/vsphere.hdp` (+ this README as `vsphere.md`) like every plugin, or upload the binary in the Drydocks view / `harbormaster drydock install`. The plugin is pure Go (govmomi) and cross-compiles with `CGO_ENABLED=0`.


## Contributors

<!-- ALL-CONTRIBUTORS-LIST:START - Do not remove or modify this section -->
<!-- prettier-ignore-start -->
<!-- markdownlint-disable -->
<!-- markdownlint-restore -->
<!-- prettier-ignore-end -->

<!-- ALL-CONTRIBUTORS-LIST:END -->

This project follows the [all-contributors](https://github.com/all-contributors/all-contributors) specification. Contributions of any kind welcome!
