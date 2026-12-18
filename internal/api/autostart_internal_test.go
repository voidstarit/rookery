package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/voidstarit/rookery/internal/qemu"
	"github.com/voidstarit/rookery/internal/store"
)

type autostartVMStub struct {
	running map[string]bool
	started []string
}

func (f *autostartVMStub) Start(ctx context.Context, vm store.VM) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.running[vm.ID] = true
	f.started = append(f.started, vm.ID)
	return nil
}

func (f *autostartVMStub) Stop(context.Context, string) error  { return nil }
func (f *autostartVMStub) Reset(context.Context, string) error { return nil }
func (f *autostartVMStub) SendCtrlAltDel(context.Context, string) error {
	return nil
}
func (f *autostartVMStub) Running(id string) bool               { return f.running[id] }
func (f *autostartVMStub) VNCSocket(string) string              { return "" }
func (f *autostartVMStub) Metrics(string) (qemu.Metrics, error) { return qemu.Metrics{}, nil }

func openAutostartStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "autostart.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func createAutostartVM(t *testing.T, st *store.Store, name string) store.VM {
	t.Helper()
	ctx := context.Background()
	disk, err := st.CreateDisk(ctx, store.Disk{
		Name: name + "-disk", SizeGB: 1, VG: "vg0", ThinPool: "pool",
	})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := st.CreateVM(ctx, store.VM{
		Name: name, VCPUs: 1, MemoryMB: 128, DiskIDs: []int64{disk.ID},
		DesiredState: store.DesiredRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	return vm
}

func createAutostartLightVM(t *testing.T, st *store.Store, name string) store.LightVM {
	t.Helper()
	ctx := context.Background()
	kernel, err := st.CreateLightVMKernel(ctx, store.LightVMKernel{
		Name: name + "-vmlinuz", Path: "/tmp/vmlinuz", FileName: "vmlinuz", SizeBytes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	initramfs, err := st.CreateLightVMInitramfs(ctx, store.LightVMInitramfs{
		Name: name + "-initramfs", Path: "/tmp/initramfs", FileName: "initramfs", SizeBytes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	vm, err := st.CreateLightVM(ctx, store.LightVM{
		Name: name, VCPUs: 1, MemoryMB: 128,
		KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: "alpine", ExecutablePath: "/bin/app",
		DesiredState: store.DesiredRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	return vm
}

func TestAutostartBudgetDefaults(t *testing.T) {
	var server Server
	size, delay := server.autostartBudget()
	if size != DefaultAutostartBatchSize || delay != DefaultAutostartBatchDelay {
		t.Fatalf("default budget = %d/%s, want %d/%s", size, delay, DefaultAutostartBatchSize, DefaultAutostartBatchDelay)
	}
	server.ConfigureAutostartBudget(2, 0)
	size, delay = server.autostartBudget()
	if size != 2 || delay != 0 {
		t.Fatalf("configured budget = %d/%s, want 2/0s", size, delay)
	}
	server.ConfigureAutostartBudget(0, -time.Second)
	size, delay = server.autostartBudget()
	if size != DefaultAutostartBatchSize || delay != 0 {
		t.Fatalf("normalized budget = %d/%s, want %d/0s", size, delay, DefaultAutostartBatchSize)
	}
}

func TestAutostartPacerWaitsBetweenBatches(t *testing.T) {
	ctx := context.Background()
	pacer := newAutostartPacer(2, 30*time.Millisecond)
	if !pacer.wait(ctx) || !pacer.wait(ctx) {
		t.Fatal("first batch did not admit two starts")
	}
	start := time.Now()
	if !pacer.wait(ctx) {
		t.Fatal("third start was rejected")
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Fatalf("third start waited %s, want at least 20ms", elapsed)
	}
	if !pacer.wait(ctx) {
		t.Fatal("fourth start was rejected")
	}
}

func TestAutostartPacerCanceledDuringDelay(t *testing.T) {
	pacer := newAutostartPacer(1, time.Hour)
	if !pacer.wait(context.Background()) {
		t.Fatal("first start was rejected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if pacer.wait(ctx) {
		t.Fatal("pacer admitted a start after cancellation")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("pacer canceled slowly: %s", elapsed)
	}
}

type blockingAutostartVMStub struct {
	autostartVMStub
	entered chan string
	release chan struct{}
}

func (f *blockingAutostartVMStub) Start(ctx context.Context, vm store.VM) error {
	f.entered <- vm.ID
	select {
	case <-f.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return f.autostartVMStub.Start(ctx, vm)
}

func TestTriggerAutostartCoalescesPendingPass(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := openAutostartStore(t)
	createAutostartVM(t, st, "vm-a")
	controller := &blockingAutostartVMStub{
		autostartVMStub: autostartVMStub{running: map[string]bool{}},
		entered:         make(chan string, 1),
		release:         make(chan struct{}),
	}
	server := &Server{store: st, vms: controller, logger: zerolog.Nop()}
	server.ConfigureAutostartBudget(1, 0)

	server.triggerAutostart(ctx)
	select {
	case <-controller.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first autostart pass did not start the VM")
	}
	server.triggerAutostart(ctx)
	close(controller.release)

	deadline := time.Now().Add(2 * time.Second)
	for {
		server.autostartStateMu.Lock()
		running := server.autostartRunning
		server.autostartStateMu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("autostart pass did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(controller.started) != 1 {
		t.Fatalf("started VMs = %d, want 1", len(controller.started))
	}
}

func TestAutostartBudgetSharedAcrossVMsAndLightVMs(t *testing.T) {
	ctx := context.Background()
	st := openAutostartStore(t)
	controller := &autostartVMStub{running: map[string]bool{}}
	lightController := &reconcileLightVMController{running: map[string]bool{}}
	server := &Server{store: st, vms: controller, lightvms: lightController, logger: zerolog.Nop()}
	server.ConfigureAutostartBudget(2, 30*time.Millisecond)

	for _, name := range []string{"vm-a", "vm-b", "vm-c", "vm-d"} {
		createAutostartVM(t, st, name)
	}
	createAutostartLightVM(t, st, "lightvm-a")

	start := time.Now()
	server.runAutostart(ctx)
	elapsed := time.Since(start)

	if len(controller.started) != 4 {
		t.Fatalf("started VMs = %d, want 4", len(controller.started))
	}
	if lightController.started != 1 {
		t.Fatalf("started LightVMs = %d, want 1", lightController.started)
	}
	// Five starts in batches of two wait twice before the next batch.
	if elapsed < 45*time.Millisecond {
		t.Fatalf("autostart elapsed = %s, want at least 45ms", elapsed)
	}
}

func TestAutostartBudgetCancelStopsRemainingVMs(t *testing.T) {
	st := openAutostartStore(t)
	controller := &autostartVMStub{running: map[string]bool{}}
	server := &Server{store: st, vms: controller, logger: zerolog.Nop()}
	server.ConfigureAutostartBudget(2, time.Hour)
	for _, name := range []string{"vm-a", "vm-b", "vm-c", "vm-d"} {
		createAutostartVM(t, st, name)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	server.runAutostart(ctx)
	elapsed := time.Since(start)

	if len(controller.started) != 2 {
		t.Fatalf("started VMs = %d, want 2", len(controller.started))
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("context error = %v, want deadline exceeded", ctx.Err())
	}
	if elapsed > time.Second {
		t.Fatalf("canceled autostart took %s", elapsed)
	}
}
