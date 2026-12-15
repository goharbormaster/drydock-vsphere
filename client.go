package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
)

// VSphereClient is a vCenter/ESXi (govmomi) drydock: nodes are
// cloned from a template VM, reconfigured (CPU/RAM/NICs/disks), and
// powered on. The connection is established lazily (Init only
// validates config) and cached per plugin process.
type VSphereClient struct {
	endpoint         *url.URL
	insecure         bool
	additional       map[string]string
	operationTimeout time.Duration
	ipLookupTimeout  time.Duration
	ipPollInterval   time.Duration

	mu     sync.Mutex
	client *govmomi.Client
	// finder is the unscoped (multi-datacenter) finder; per-operation
	// scoped finders are derived via scopedFinder. The client is
	// safe for concurrent use (govmomi client is), finders are not
	// shared across DCs.
	finder *find.Finder
}

func (c *VSphereClient) Init(config model.PluginConfig) error {
	rawURL := strings.TrimSpace(config.Conn["baseURL"])
	if rawURL == "" {
		return fmt.Errorf("missing 'baseURL' in connection config")
	}
	parsed, err := url.ParseRequestURI(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("invalid 'baseURL' %q: must be a valid http or https URL", rawURL)
	}
	username := strings.TrimSpace(config.Conn["username"])
	password := config.Conn["password"]
	if parsed.User == nil {
		if username == "" {
			return fmt.Errorf("missing 'username' in connection config (or embed userinfo in baseURL)")
		}
		parsed.User = url.UserPassword(username, password)
	}
	c.endpoint = parsed
	c.insecure = strings.EqualFold(strings.TrimSpace(config.Conn["insecureSkipVerify"]), "true")
	c.additional = config.Additional
	c.operationTimeout = secondsSetting(config.Settings, "operationTimeoutSeconds", defaultOperationTimeout)
	c.ipLookupTimeout = secondsSetting(config.Settings, "ipLookupTimeoutSeconds", defaultIPLookupTimeout)
	c.ipPollInterval = secondsSetting(config.Settings, "ipPollIntervalSeconds", defaultIPPollInterval)
	return nil
}

// secondsSetting parses an integer-seconds plugin setting, falling
// back (with a warning) when unset, non-numeric, or non-positive.
func secondsSetting(settings map[string]string, key string, fallback time.Duration) time.Duration {
	raw, ok := settings[key]
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	secs, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || secs <= 0 {
		slog.Warn("ignoring invalid plugin setting value, using default",
			"key", key, "value", raw, "default", fallback.String())
		return fallback
	}
	return time.Duration(secs) * time.Second
}

func (c *VSphereClient) opTimeout() time.Duration {
	if c.operationTimeout > 0 {
		return c.operationTimeout
	}
	return defaultOperationTimeout
}

func (c *VSphereClient) ipTimeout() time.Duration {
	if c.ipLookupTimeout > 0 {
		return c.ipLookupTimeout
	}
	return defaultIPLookupTimeout
}

// ensureClient connects (once) and prepares the unscoped finder.
// Datacenter scoping happens per operation (see datacenterForNode):
// nodes may be spread across datacenters, so no single DC is pinned
// on the shared finder.
func (c *VSphereClient) ensureClient(ctx context.Context) (*govmomi.Client, *find.Finder, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil {
		return c.client, c.finder, nil
	}
	client, err := govmomi.NewClient(ctx, c.endpoint, c.insecure)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to %s: %w", c.endpoint.Redacted(), err)
	}
	c.client = client
	c.finder = find.NewFinder(client.Client, false)
	return client, c.finder, nil
}

// scopedFinder returns a finder pinned to one datacenter.
func (c *VSphereClient) scopedFinder(dc *object.Datacenter) *find.Finder {
	f := find.NewFinder(c.client.Client, false)
	f.SetDatacenter(dc)
	return f
}

// splitCommaList parses a comma-separated additional-field value:
// trims entries, drops empties, de-duplicates preserving order.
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

// roleFromVMName infers the node pool from the generated node name
// (`<cluster>-<role>-<nn>.<domain>`; roles: control-plane, worker, lb).
// CreateVMArgs carries no explicit role, and host-generated names are
// the contract other drydocks already rely on for naming.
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

// nodeIndexFromName extracts the 0-based node index from a generated
// node name (`...-03.k8s.local` → 2). Unparseable names yield 0.
func nodeIndexFromName(name string) int {
	base := name
	if i := strings.Index(base, "."); i >= 0 {
		base = base[:i]
	}
	parts := strings.Split(base, "-")
	last := parts[len(parts)-1]
	n, err := strconv.Atoi(last)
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

// datacentersForRole returns the configured datacenter list (the
// `datacenters` stringlist field, stored comma-joined). The role
// parameter is retained for call-site symmetry with other drydocks;
// placement is deployment-wide. Empty result means "use the
// default datacenter".
func (c *VSphereClient) datacentersForRole(role string) []string {
	_ = role
	return splitCommaList(c.additional["datacenters"])
}

// datacenterNameForNode picks the datacenter name for a node:
// round-robin across its pool's list by node index (01→first,
// 02→second, …, wraparound). "" means the default datacenter.
func (c *VSphereClient) datacenterNameForNode(vmName string) string {
	list := c.datacentersForRole(roleFromVMName(vmName))
	return pickRoundRobin(list, nodeIndexFromName(vmName))
}

// allConfiguredDatacenters is the union (order-preserving) of every
// configured datacenter name across pools — used to search for an
// existing VM wherever it was placed.
func (c *VSphereClient) allConfiguredDatacenters() []string {
	seen := map[string]bool{}
	var out []string
	for _, role := range []string{"controlPlane", "worker", "lb", ""} {
		for _, dc := range c.datacentersForRole(role) {
			if !seen[dc] {
				seen[dc] = true
				out = append(out, dc)
			}
		}
	}
	return out
}

// networkForNIC resolves the network name for one NIC of one node:
// per-interface value (comma list rotates by node index) →
// deployment `networks` list (rotates by node index) → ""
// (leave template NIC alone).
func (c *VSphereClient) networkForNIC(cfg model.CreateVMArgs, nicIdx int) string {
	nodeIdx := nodeIndexFromName(cfg.Name)
	if nicIdx < len(cfg.Networks) {
		if list := splitCommaList(cfg.Networks[nicIdx].NetworkConfig["network"]); len(list) > 0 {
			return pickRoundRobin(list, nodeIdx)
		}
	}
	if list := splitCommaList(c.additional["networks"]); len(list) > 0 {
		return pickRoundRobin(list, nodeIdx)
	}
	return ""
}

// anyNetworkConfigured reports whether any NIC-level network
// resolution would produce a name for this VM.
func (c *VSphereClient) anyNetworkConfigured(cfg model.CreateVMArgs) bool {
	for i := range cfg.Networks {
		if c.networkForNIC(cfg, i) != "" {
			return true
		}
	}
	return len(cfg.Networks) == 0 && c.networkForNIC(cfg, 0) != ""
}

// datacenterForNode resolves the datacenter + scoped finder for a new
// VM placement (round-robin across the pool's datacenter list).
func (c *VSphereClient) datacenterForNode(ctx context.Context, vmName string) (*object.Datacenter, *find.Finder, error) {
	_, finder, err := c.ensureClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	name := c.datacenterNameForNode(vmName)
	var dc *object.Datacenter
	if name != "" {
		dc, err = finder.Datacenter(ctx, name)
	} else {
		dc, err = finder.DefaultDatacenter(ctx)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find datacenter %q: %w", name, err)
	}
	return dc, c.scopedFinder(dc), nil
}

func waitTask(ctx context.Context, task *object.Task) error {
	return task.Wait(ctx)
}

func waitTaskResult(ctx context.Context, task *object.Task) (*types.TaskInfo, error) {
	return task.WaitForResult(ctx)
}

var errVMNotFound = errors.New("vm not found")

// finderVM resolves a VM by name across every configured
// datacenter (round-robin placement means it may live in any of
// them). The returned finder is scoped to the datacenter the VM was
// found in, for follow-up network/datastore operations. With no
// datacenters configured it searches the default datacenter only
// (the pre-multi-DC behavior). A genuine miss returns
// errVMNotFound; other lookup failures are returned as-is so
// callers do not mistake an API outage for "VM does not exist"
// (which would clone over a live VM).
func (c *VSphereClient) finderVM(ctx context.Context, name string) (*object.VirtualMachine, *find.Finder, error) {
	_, finder, err := c.ensureClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	names := c.allConfiguredDatacenters()
	if len(names) == 0 {
		dc, derr := finder.DefaultDatacenter(ctx)
		if derr != nil {
			return nil, nil, derr
		}
		scoped := c.scopedFinder(dc)
		vm, verr := scoped.VirtualMachine(ctx, name)
		if verr != nil {
			var notFound *find.NotFoundError
			if errors.As(verr, &notFound) {
				return nil, scoped, errVMNotFound
			}
			return nil, scoped, verr
		}
		return vm, scoped, nil
	}
	for _, dcName := range names {
		dc, derr := finder.Datacenter(ctx, dcName)
		if derr != nil {
			continue // misconfigured name surfaces on create; search is best-effort
		}
		scoped := c.scopedFinder(dc)
		vm, verr := scoped.VirtualMachine(ctx, name)
		if verr == nil {
			return vm, scoped, nil
		}
		var notFound *find.NotFoundError
		if !errors.As(verr, &notFound) {
			return nil, scoped, verr
		}
	}
	return nil, finder, errVMNotFound
}
