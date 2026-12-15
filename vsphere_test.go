package main

import (
	"context"
	"testing"
	"time"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/simulator"
)

// TestVSphereWithSimulator drives the full lifecycle against
// govmomi's in-memory vCenter simulator.
func TestVSphereLifecycleWithSimulator(t *testing.T) {
	m := simulator.VPX()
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
	finder := find.NewFinder(gc.Client, true)
	dc, err := finder.DefaultDatacenter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	finder.SetDatacenter(dc)
	tmpl, err := finder.VirtualMachine(ctx, "DC0_H0_VM0")
	if err != nil {
		t.Fatal(err)
	}
	if task, err := tmpl.PowerOff(ctx); err != nil {
		t.Fatal(err)
	} else if err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tmpl.MarkAsTemplate(ctx); err != nil {
		t.Fatal(err)
	}

	c := &VSphereClient{}
	if err := c.Init(model.PluginConfig{
		Conn: map[string]string{"baseURL": server.URL.String()},
		Settings: map[string]string{
			"ipLookupTimeoutSeconds": "1",
			"ipPollIntervalSeconds":  "1",
		},
	}); err != nil {
		t.Fatal(err)
	}

	create := model.CreateVMArgs{
		VMArgs:   model.VMArgs{ClusterName: "demo", Name: "demo-worker-01"},
		CPU:      2,
		RAM:      4096,
		Template: "DC0_H0_VM0",
	}
	if err := c.CreateVM(create); err != nil {
		t.Fatal(err)
	}

	// The clone landed in the datacenter VM folder and is powered on.
	cloned, _, err := c.finderVM(ctx, "demo-worker-01")
	if err != nil || cloned == nil {
		t.Fatalf("cloned VM lookup = %v, %v", cloned, err)
	}
	if st, err := c.GetVMPowerState(create.VMArgs); err != nil || st != model.PowerStateOn {
		t.Fatalf("power = %q, %v, want on", st, err)
	}

	// Guest IPs are empty in the simulator: GetVMIP must time out
	// cleanly (1s budget from settings), not return a bogus IP.
	c.ipPollInterval = time.Millisecond
	if _, err := c.GetVMIP(create.VMArgs); err == nil {
		t.Fatal("GetVMIP must fail when the guest never reports an IP")
	}

	if err := c.StopVM(create.VMArgs); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.GetVMPowerState(create.VMArgs); st != model.PowerStateOff {
		t.Fatalf("after stop power = %q, want off", st)
	}
	if err := c.StartVM(create.VMArgs); err != nil {
		t.Fatal(err)
	}

	if err := c.DeleteVM(model.DeleteVMArgs{VMArgs: create.VMArgs}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.finderVM(ctx, "demo-worker-01"); err == nil {
		t.Fatal("VM should be gone after delete")
	}
	// Idempotent delete.
	if err := c.DeleteVM(model.DeleteVMArgs{VMArgs: create.VMArgs}); err != nil {
		t.Fatalf("second delete: %v", err)
	}
}
