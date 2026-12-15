package main

import (
	"context"
	"testing"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/types"
)

func clientWithAdditional(additional map[string]string) *VSphereClient {
	c := &VSphereClient{}
	if err := c.Init(model.PluginConfig{
		Conn:       map[string]string{"baseURL": "https://127.0.0.1/sdk", "username": "admin", "password": "pw"},
		Additional: additional,
	}); err != nil {
		panic(err)
	}
	return c
}

func TestDatacenterRoundRobinByNodeNumber(t *testing.T) {
	c := clientWithAdditional(map[string]string{"datacenters": "DC0, DC1, DC2"})
	// User scenario: 3 datacenters, 6 workers → 1:DC0 2:DC1 3:DC2 4:DC0 5:DC1 6:DC2.
	want := []string{"DC0", "DC1", "DC2", "DC0", "DC1", "DC2"}
	for i, w := range want {
		name := "demo-worker-0" + string(rune('1'+i))
		if got := c.datacenterNameForNode(name); got != w {
			t.Errorf("%s → %q, want %q", name, got, w)
		}
	}
}

func TestDatacenterOnlyFieldAndLegacyIgnored(t *testing.T) {
	// Only the `datacenters` stringlist field is honored; the old
	// per-pool/legacy keys are ignored (removed from the schema).
	c := clientWithAdditional(map[string]string{
		"datacenters":            "DC0, DC1",
		"datacenterWorker":       "DC2",
		"datacenterControlPlane": "DC1, DC0",
		"datacenter":             "DC9",
	})
	if got := c.datacenterNameForNode("demo-worker-07.k8s.local"); got != "DC0" {
		t.Errorf("worker-07 = %q, want DC0 (datacenters list only)", got)
	}
	if got := c.datacenterNameForNode("demo-control-plane-02.k8s.local"); got != "DC1" {
		t.Errorf("cp-02 = %q, want DC1", got)
	}
	legacyOnly := clientWithAdditional(map[string]string{"datacenter": "DC9"})
	if got := legacyOnly.datacenterNameForNode("demo-worker-05.k8s.local"); got != "" {
		t.Errorf("legacy-only = %q, want empty (default DC)", got)
	}
	c2 := clientWithAdditional(map[string]string{})
	if got := c2.datacenterNameForNode("demo-worker-05.k8s.local"); got != "" {
		t.Errorf("unconfigured = %q, want empty (default DC)", got)
	}
}

func TestNetworkRoundRobin(t *testing.T) {
	c := clientWithAdditional(map[string]string{"networks": "pg-a, pg-b, pg-c"})
	cfg := model.CreateVMArgs{VMArgs: model.VMArgs{Name: "demo-worker-04.k8s.local"}}
	// Node 04 → index 3 → pg-a (wrap); node 05 → pg-b.
	if got := c.networkForNIC(cfg, 0); got != "pg-a" {
		t.Errorf("worker-04 net = %q, want pg-a", got)
	}
	cfg2 := model.CreateVMArgs{VMArgs: model.VMArgs{Name: "demo-worker-05.k8s.local"}}
	if got := c.networkForNIC(cfg2, 0); got != "pg-b" {
		t.Errorf("worker-05 net = %q, want pg-b", got)
	}
	// Per-interface comma list also rotates.
	cfg3 := model.CreateVMArgs{
		VMArgs:   model.VMArgs{Name: "demo-worker-02.k8s.local"},
		Networks: []model.Network{{NetworkConfig: map[string]string{"network": "pg-x, pg-y"}}},
	}
	if got := c.networkForNIC(cfg3, 0); got != "pg-y" {
		t.Errorf("worker-02 per-NIC net = %q, want pg-y", got)
	}
}

func TestSplitCommaListDedupes(t *testing.T) {
	got := splitCommaList(" DC1, DC2 ,DC1,, DC3 ")
	want := []string{"DC1", "DC2", "DC3"}
	if len(got) != len(want) {
		t.Fatalf("splitCommaList = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

// TestVSphereMultiDatacenterPlacement drives creates against a
// 3-datacenter govmomi simulator: workers 01..04 must land in
// DC0, DC1, DC2, DC0 respectively.
func TestVSphereMultiDatacenterPlacement(t *testing.T) {
	m := simulator.VPX()
	m.Datacenter = 3
	defer m.Remove()
	if err := m.Create(); err != nil {
		t.Fatal(err)
	}
	server := m.Service.NewServer()
	defer server.Close()

	ctx := context.Background()
	gc, err := govmomi.NewClient(ctx, server.URL, true)
	if err != nil {
		t.Fatal(err)
	}
	baseFinder := find.NewFinder(gc.Client, false)

	// Prepare a same-named template ("golden") in every datacenter,
	// mirroring a real multi-DC vCenter layout.
	for i := 0; i < 3; i++ {
		dcName := "DC" + string(rune('0'+i))
		dc, err := baseFinder.Datacenter(ctx, dcName)
		if err != nil {
			t.Fatalf("datacenter %s: %v", dcName, err)
		}
		scoped := find.NewFinder(gc.Client, false)
		scoped.SetDatacenter(dc)
		src, err := scoped.VirtualMachine(ctx, dcName+"_H0_VM0")
		if err != nil {
			t.Fatalf("seed vm in %s: %v", dcName, err)
		}
		if task, err := src.PowerOff(ctx); err == nil {
			_ = task.Wait(ctx)
		}
		folders, err := dc.Folders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		task, err := src.Clone(ctx, folders.VmFolder, "golden", types.VirtualMachineCloneSpec{PowerOn: false, Template: false})
		if err != nil {
			t.Fatalf("clone golden in %s: %v", dcName, err)
		}
		if err := task.Wait(ctx); err != nil {
			t.Fatalf("clone golden wait %s: %v", dcName, err)
		}
		golden, err := scoped.VirtualMachine(ctx, "golden")
		if err != nil {
			t.Fatal(err)
		}
		if err := golden.MarkAsTemplate(ctx); err != nil {
			t.Fatalf("mark golden template in %s: %v", dcName, err)
		}
	}

	c := &VSphereClient{}
	if err := c.Init(model.PluginConfig{
		Conn:       map[string]string{"baseURL": server.URL.String()},
		Additional: map[string]string{"datacenters": "DC0, DC1, DC2"},
	}); err != nil {
		t.Fatal(err)
	}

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
			Template: "golden",
		}
		if err := c.CreateVM(create); err != nil {
			t.Fatalf("CreateVM %s: %v", name, err)
		}
	}

	// Each worker must exist in exactly its round-robin datacenter.
	wantDC := []string{"DC0", "DC1", "DC2", "DC0"}
	for idx, name := range names {
		for d := 0; d < 3; d++ {
			dcName := "DC" + string(rune('0'+d))
			dc, err := baseFinder.Datacenter(ctx, dcName)
			if err != nil {
				t.Fatal(err)
			}
			scoped := find.NewFinder(gc.Client, false)
			scoped.SetDatacenter(dc)
			_, vmErr := scoped.VirtualMachine(ctx, name)
			found := vmErr == nil
			want := dcName == wantDC[idx]
			if found != want {
				t.Errorf("%s in %s: found=%v want=%v", name, dcName, found, want)
			}
		}
	}

	// Power/delete resolve across datacenters too.
	if err := c.DeleteVM(model.DeleteVMArgs{VMArgs: model.VMArgs{ClusterName: "demo", Name: names[2]}}); err != nil {
		t.Fatalf("DeleteVM %s: %v", names[2], err)
	}
	dc2, _ := baseFinder.Datacenter(ctx, "DC2")
	scoped2 := find.NewFinder(gc.Client, false)
	scoped2.SetDatacenter(dc2)
	if _, err := scoped2.VirtualMachine(ctx, names[2]); err == nil {
		t.Errorf("%s still exists in DC2 after delete", names[2])
	}
}
