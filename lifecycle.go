package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	model "github.com/goharbormaster/harbormaster/pkg/plugins"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"
)

func (c *VSphereClient) resolveFolder(ctx context.Context, finder *find.Finder, dc *object.Datacenter) (*object.Folder, error) {
	if path := strings.TrimSpace(c.additional["folder"]); path != "" {
		return finder.Folder(ctx, path)
	}
	folders, err := dc.Folders(ctx)
	if err != nil {
		return nil, err
	}
	return folders.VmFolder, nil
}

func (c *VSphereClient) resolveDatastore(ctx context.Context, finder *find.Finder) (*object.Datastore, error) {
	if name := strings.TrimSpace(c.additional["datastore"]); name != "" {
		return finder.Datastore(ctx, name)
	}
	list, err := finder.DatastoreList(ctx, "*")
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("no datastore found in datacenter")
	}
	return list[0], nil
}

// applyNetworks replaces the VM's NICs with the configured ones
// (powered-off only), resolved inside the VM's datacenter (finder
// must be scoped to it). With no network names configured anywhere
// the template NICs are left untouched.
func (c *VSphereClient) applyNetworks(ctx context.Context, vm *object.VirtualMachine, cfg model.CreateVMArgs, finder *find.Finder) error {
	if !c.anyNetworkConfigured(cfg) {
		return nil
	}
	devices, err := vm.Device(ctx)
	if err != nil {
		return err
	}
	if existing := devices.SelectByType(&types.VirtualEthernetCard{}); len(existing) > 0 {
		if err := vm.RemoveDevice(ctx, false, existing...); err != nil {
			return fmt.Errorf("removing template NICs: %w", err)
		}
		// Refresh the device list after removal.
		devices, err = vm.Device(ctx)
		if err != nil {
			return err
		}
	}
	for i := range cfg.Networks {
		name := c.networkForNIC(cfg, i)
		if name == "" {
			continue
		}
		networkObj, err := finder.Network(ctx, name)
		if err != nil {
			return fmt.Errorf("finding network %q: %w", name, err)
		}
		backing, err := networkObj.EthernetCardBackingInfo(ctx)
		if err != nil {
			return err
		}
		dev, err := devices.CreateEthernetCard("vmxnet3", backing)
		if err != nil {
			return err
		}
		if err := vm.AddDevice(ctx, dev); err != nil {
			return fmt.Errorf("adding NIC %d (%s): %w", i, name, err)
		}
		slog.Info("configured NIC", "vm", cfg.Name, "nic", i, "network", name)
	}
	return nil
}

// ensureDisks attaches additional disks (index >= 1) as new virtual
// disks. Disk 0 is the template's root disk (size changes are not
// attempted — pick a template with a fitting root disk).
func (c *VSphereClient) ensureDisks(ctx context.Context, vm *object.VirtualMachine, disks []model.Disk, finder *find.Finder) error {
	extra := 0
	for _, d := range disks {
		if d.SizeGB > 0 {
			extra++
		}
	}
	if extra <= 1 {
		return nil // only the root disk
	}
	ds, err := c.resolveDatastore(ctx, finder)
	if err != nil {
		return err
	}
	devices, err := vm.Device(ctx)
	if err != nil {
		return err
	}
	controller := devices.PickController(&types.VirtualSCSIController{})
	for i, disk := range disks {
		if i == 0 {
			continue
		}
		d := devices.CreateDisk(controller, ds.Reference(), "")
		d.CapacityInKB = int64(disk.SizeGB) * 1024 * 1024
		if err := vm.AddDevice(ctx, d); err != nil {
			return fmt.Errorf("adding disk %d (%dGiB): %w", i, disk.SizeGB, err)
		}
		slog.Info("attached disk", "vm", vm.Name(), "disk", i, "sizeGB", disk.SizeGB, "datastore", ds.Name())
	}
	return nil
}

func (c *VSphereClient) reconfigure(ctx context.Context, vm *object.VirtualMachine, cfg model.CreateVMArgs) error {
	spec := types.VirtualMachineConfigSpec{}
	if cfg.CPU > 0 {
		spec.NumCPUs = int32(cfg.CPU)
	}
	if cfg.RAM > 0 {
		spec.MemoryMB = int64(cfg.RAM)
	}
	if spec.NumCPUs == 0 && spec.MemoryMB == 0 {
		return nil
	}
	task, err := vm.Reconfigure(ctx, spec)
	if err != nil {
		return err
	}
	return waitTask(ctx, task)
}

func (c *VSphereClient) powerOn(ctx context.Context, vm *object.VirtualMachine) error {
	state, err := vm.PowerState(ctx)
	if err != nil {
		return err
	}
	if state == types.VirtualMachinePowerStatePoweredOn {
		return nil
	}
	task, err := vm.PowerOn(ctx)
	if err != nil {
		return err
	}
	return waitTask(ctx, task)
}

func (c *VSphereClient) powerOff(ctx context.Context, vm *object.VirtualMachine) error {
	state, err := vm.PowerState(ctx)
	if err != nil {
		return err
	}
	if state == types.VirtualMachinePowerStatePoweredOff {
		return nil
	}
	// Graceful guest shutdown first when tools are running.
	if err := vm.ShutdownGuest(ctx); err == nil {
		if werr := vm.WaitForPowerState(ctx, types.VirtualMachinePowerStatePoweredOff); werr == nil {
			return nil
		}
		slog.Warn("guest shutdown did not complete, falling back to power off", "vm", vm.Name())
	} else {
		slog.Warn("guest shutdown failed, falling back to power off", "vm", vm.Name(), "error", err)
	}
	task, err := vm.PowerOff(ctx)
	if err != nil {
		return err
	}
	return waitTask(ctx, task)
}

func (c *VSphereClient) destroyVM(ctx context.Context, vm *object.VirtualMachine) error {
	if err := c.powerOff(ctx, vm); err != nil {
		return err
	}
	task, err := vm.Destroy(ctx)
	if err != nil {
		return err
	}
	return waitTask(ctx, task)
}

func (c *VSphereClient) CreateVM(cfg model.CreateVMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()

	existing, existingFinder, err := c.finderVM(ctx, cfg.Name)
	if err != nil && !errors.Is(err, errVMNotFound) {
		return fmt.Errorf("looking up VM %q: %w", cfg.Name, err)
	}
	if existing != nil {
		if !cfg.Force {
			slog.Info("VM already exists and force=false, resuming it", "cluster", cfg.ClusterName, "name", cfg.Name)
			state, serr := existing.PowerState(ctx)
			if serr != nil {
				return serr
			}
			if state == types.VirtualMachinePowerStatePoweredOff {
				if err := c.reconfigure(ctx, existing, cfg); err != nil {
					return fmt.Errorf("reconciling existing VM config: %w", err)
				}
				if err := c.applyNetworks(ctx, existing, cfg, existingFinder); err != nil {
					return err
				}
				if err := c.ensureDisks(ctx, existing, cfg.Disks, existingFinder); err != nil {
					return err
				}
			}
			return c.powerOn(ctx, existing)
		}
		if err := c.destroyVM(ctx, existing); err != nil {
			return fmt.Errorf("deleting existing VM %q for recreate: %w", cfg.Name, err)
		}
	}

	templateName := strings.TrimSpace(cfg.Template)
	if templateName == "" {
		return fmt.Errorf("no template given: set the deploy template to a template VM name or inventory path")
	}
	// Placement: round-robin across the pool's datacenters by node
	// number (worker-01→DC1, worker-02→DC2, …, wrapping). The
	// template must exist in the target datacenter (vSphere clones
	// stay within a datacenter).
	dc, finder, err := c.datacenterForNode(ctx, cfg.Name)
	if err != nil {
		return err
	}
	slog.Info("placing VM", "cluster", cfg.ClusterName, "name", cfg.Name, "datacenter", dc.Name())
	tmpl, terr := finder.VirtualMachine(ctx, templateName)
	if terr != nil {
		var notFound *find.NotFoundError
		if errors.As(terr, &notFound) {
			return fmt.Errorf("template VM %q not found in datacenter %q", templateName, dc.Name())
		}
		return fmt.Errorf("looking up template %q in datacenter %q: %w", templateName, dc.Name(), terr)
	}
	folder, err := c.resolveFolder(ctx, finder, dc)
	if err != nil {
		return fmt.Errorf("resolving target folder: %w", err)
	}
	spec := types.VirtualMachineCloneSpec{
		PowerOn:  false,
		Template: false,
	}
	ds, err := c.resolveDatastore(ctx, finder)
	if err != nil {
		return err
	}
	dsRef := ds.Reference()
	spec.Location.Datastore = &dsRef
	// Templates carry no resource pool of their own; the clone must
	// name one explicitly (prefer the template's pool, else the
	// datacenter's first resource pool).
	pool, perr := tmpl.ResourcePool(ctx)
	if perr != nil || pool == nil {
		pools, lerr := finder.ResourcePoolList(ctx, "*")
		if lerr != nil || len(pools) == 0 {
			return fmt.Errorf("resolving template resource pool: %v", perr)
		}
		pool = pools[0]
	}
	poolRef := pool.Reference()
	spec.Location.Pool = &poolRef
	slog.Info("cloning template VM", "cluster", cfg.ClusterName, "name", cfg.Name, "template", templateName)
	task, err := tmpl.Clone(ctx, folder, cfg.Name, spec)
	if err != nil {
		return fmt.Errorf("cloning template %q: %w", templateName, err)
	}
	info, err := waitTaskResult(ctx, task)
	if err != nil {
		return fmt.Errorf("clone task: %w", err)
	}
	ref, ok := info.Result.(types.ManagedObjectReference)
	if !ok {
		return fmt.Errorf("clone result has no VM reference (%T)", info.Result)
	}
	gc, _, _ := c.ensureClient(ctx)
	vm := object.NewVirtualMachine(gc.Client, ref)
	if err := c.reconfigure(ctx, vm, cfg); err != nil {
		return fmt.Errorf("configuring VM hardware: %w", err)
	}
	if err := c.applyNetworks(ctx, vm, cfg, finder); err != nil {
		return err
	}
	if err := c.ensureDisks(ctx, vm, cfg.Disks, finder); err != nil {
		return err
	}
	if err := c.powerOn(ctx, vm); err != nil {
		return fmt.Errorf("powering on VM %q: %w", cfg.Name, err)
	}
	slog.Info("VM created and powered on", "cluster", cfg.ClusterName, "name", cfg.Name)
	return nil
}

func (c *VSphereClient) DeleteVM(cfg model.DeleteVMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, _, err := c.finderVM(ctx, cfg.Name)
	if err != nil {
		if errors.Is(err, errVMNotFound) {
			slog.Debug("VM not found, skipping deletion", "cluster", cfg.ClusterName, "name", cfg.Name)
			return nil
		}
		return fmt.Errorf("looking up VM %q: %w", cfg.Name, err)
	}
	if err := c.destroyVM(ctx, vm); err != nil {
		return fmt.Errorf("deleting VM %q: %w", cfg.Name, err)
	}
	slog.Info("deleted VM", "cluster", cfg.ClusterName, "name", cfg.Name)
	return nil
}

func (c *VSphereClient) GetVMIP(cfg model.VMArgs) (string, error) {
	vm, _, err := c.finderVM(context.Background(), cfg.Name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.ipTimeout())
	defer cancel()
	ip, err := vm.WaitForIP(ctx, true)
	if err != nil {
		return "", fmt.Errorf("waiting for guest IP of %q: %w", cfg.Name, err)
	}
	return ip, nil
}

func (c *VSphereClient) StartVM(cfg model.VMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, _, err := c.finderVM(ctx, cfg.Name)
	if err != nil {
		return err
	}
	return c.powerOn(ctx, vm)
}

func (c *VSphereClient) StopVM(cfg model.VMArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, _, err := c.finderVM(ctx, cfg.Name)
	if err != nil {
		return err
	}
	return c.powerOff(ctx, vm)
}

func (c *VSphereClient) GetVMPowerState(cfg model.VMArgs) (model.PowerState, error) {
	ctx, cancel := context.WithTimeout(context.Background(), c.opTimeout())
	defer cancel()
	vm, _, err := c.finderVM(ctx, cfg.Name)
	if err != nil {
		return model.PowerStateUnknown, err
	}
	state, err := vm.PowerState(ctx)
	if err != nil {
		return model.PowerStateUnknown, err
	}
	switch state {
	case types.VirtualMachinePowerStatePoweredOn:
		return model.PowerStateOn, nil
	case types.VirtualMachinePowerStatePoweredOff, types.VirtualMachinePowerStateSuspended:
		return model.PowerStateOff, nil
	default:
		return model.PowerStateUnknown, nil
	}
}
