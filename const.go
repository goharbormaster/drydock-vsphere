package main

import (
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
)

// Fallback defaults for the operator-editable plugin settings below
// (Settings → Drydocks). Values come from PluginConfig.Settings at
// Init; these constants apply when a setting is unset or invalid.
const (
	defaultOperationTimeout = 5 * time.Minute
	defaultIPLookupTimeout  = 2 * time.Minute
	defaultIPPollInterval   = 3 * time.Second
)

var ConnectionSchema = []model.ConnFieldSchema{
	{
		Key:         "baseURL",
		Hint:        "vCenter or ESXi endpoint URL, e.g. https://vcenter.example.com.",
		Label:       "vCenter / ESXi URL",
		Labels:      map[string]string{"en": "vCenter / ESXi URL"},
		Type:        "text",
		Placeholder: "https://vcenter.local/sdk",
		Required:    true,
	},
	{
		Key:         "username",
		Hint:        "Account name for API sign-in (needs VM provisioning rights).",
		Label:       "Username",
		Labels:      map[string]string{"en": "Username"},
		Type:        "text",
		Placeholder: "administrator@vsphere.local",
	},
	{
		Key:    "password",
		Hint:   "Password for the account above (stored write-only, never shown back).",
		Label:  "Password",
		Labels: map[string]string{"en": "Password"},
		Type:   "password",
	},
	{
		Key:         "insecureSkipVerify",
		Hint:        "Skip TLS certificate verification for the endpoint (lab only \u2014 prefer a trusted certificate).",
		Label:       "Skip TLS verification",
		Labels:      map[string]string{"en": "Skip TLS verification"},
		Type:        "text",
		Placeholder: "false (true for self-signed lab certificates)",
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
		Description:  "Per-operation vSphere API timeout (clone, reconfigure, power, delete).",
		Descriptions: map[string]string{"en": "Per-operation vSphere API timeout (clone, reconfigure, power, delete)."},
	},
	{
		Key:          "ipLookupTimeoutSeconds",
		Hint:         "How long to wait for the VM IP address to appear after boot, in seconds.",
		Label:        "IP lookup timeout (seconds)",
		Labels:       map[string]string{"en": "IP lookup timeout (seconds)"},
		Type:         "number",
		Placeholder:  "120",
		Default:      "120",
		Description:  "Overall budget for GetVMIP while waiting for VMware Tools to report a guest IP.",
		Descriptions: map[string]string{"en": "Overall budget for GetVMIP while waiting for VMware Tools to report a guest IP."},
	},
	{
		Key:          "ipPollIntervalSeconds",
		Hint:         "Delay between IP address polls while waiting for the VM to report an address, in seconds.",
		Label:        "IP poll interval (seconds)",
		Labels:       map[string]string{"en": "IP poll interval (seconds)"},
		Type:         "number",
		Placeholder:  "3",
		Default:      "3",
		Description:  "Delay between guest-IP polls during IP lookup.",
		Descriptions: map[string]string{"en": "Delay between guest-IP polls during IP lookup."},
	},
}

// AdditionalSchema declares deployment-wide additional fields.
var AdditionalSchema = []model.AdditionalFieldSchema{
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "datacenters",
			Hint:        "vCenter datacenters, one per row \u2014 nodes rotate round-robin across them; template, folder, datastore, and network resolve inside each node's datacenter.",
			Label:       "Datacenters",
			Labels:      map[string]string{"en": "Datacenters"},
			Type:        "stringlist",
			Placeholder: "Datacenter name, e.g. DC1 — click Add for more",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "folder",
			Hint:        "Folder path (relative to the datacenter) where node VMs are created.",
			Label:       "VM folder",
			Labels:      map[string]string{"en": "VM folder"},
			Type:        "text",
			Placeholder: "Inventory path of the target VM folder (empty = datacenter VM folder)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "datastore",
			Hint:        "Datastore or datastore cluster for VM disks in each datacenter.",
			Label:       "Datastore",
			Labels:      map[string]string{"en": "Datastore"},
			Type:        "text",
			Placeholder: "Datastore name for clones/new disks (empty = template's datastore)",
		},
	},
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "networks",
			Hint:        "Port group names, one per row \u2014 nodes rotate round-robin across them.",
			Label:       "Networks",
			Labels:      map[string]string{"en": "Networks"},
			Type:        "stringlist",
			Placeholder: "Network name, e.g. VM Network — click Add for more",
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

// PerNodeSchema declares per-network fields: the port group a
// node's NIC attaches to (overrides the deployment network).
var PerNodeSchema = []model.PerNodeFieldSchema{
	{
		ConnFieldSchema: model.ConnFieldSchema{
			Key:         "network",
			Hint:        "Port group for this node's interface (overrides the deployment networks list).",
			Label:       "Network",
			Labels:      map[string]string{"en": "Network"},
			Type:        "text",
			Placeholder: "Port group name for this NIC — comma-separated list rotates round-robin (optional)",
		},
		Target: model.PerNodeTargetNetwork,
	},
}
