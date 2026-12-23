package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/voidstarit/rookery/internal/fleet"
	"github.com/voidstarit/rookery/internal/host"
	"github.com/voidstarit/rookery/internal/lightvm"
	"github.com/voidstarit/rookery/internal/qemu"
	"github.com/voidstarit/rookery/internal/readiness"
	"github.com/voidstarit/rookery/internal/store"
)

type coverageGatewayReadiness struct{ ready bool }

func (r coverageGatewayReadiness) Ready() bool { return r.ready }
func (r coverageGatewayReadiness) Status() readiness.Status {
	component := readiness.ComponentStatus{Ready: r.ready, State: "ready"}
	return readiness.Status{
		Ready: r.ready, ThinPool: readiness.ThinPoolStatus{ComponentStatus: component, VG: "vg0", Name: "pool"},
		VPP: readiness.VPPStatus{ComponentStatus: component, Socket: "/run/vpp/api.sock"},
	}
}

type fleetCoverageRuntime struct {
	running           map[string]bool
	prepareErr        error
	startErr          error
	stopErr           error
	cleanupErr        error
	stopLeavesRunning bool
	onPrepare         func(store.LightVM)
	started           []string
}

func (f *fleetCoverageRuntime) PrepareLightVM(_ context.Context, vm store.LightVM) (lightvm.PreparedLightVM, error) {
	if f.prepareErr != nil {
		return lightvm.PreparedLightVM{}, f.prepareErr
	}
	if f.onPrepare != nil {
		f.onPrepare(vm)
	}
	return lightvm.PreparedLightVM{LightVMID: vm.ID, Container: "coverage-" + vm.ID}, nil
}

func (f *fleetCoverageRuntime) StartPreparedLightVM(_ context.Context, prepared *lightvm.PreparedLightVM, vm store.LightVM, _ qemu.StartPlan) error {
	if f.startErr != nil {
		if errors.Is(f.startErr, qemu.ErrAlreadyRunning) {
			f.running[vm.ID] = true
		}
		return f.startErr
	}
	prepared.QEMUStarted = true
	f.running[vm.ID] = true
	f.started = append(f.started, vm.ID)
	return nil
}

func (f *fleetCoverageRuntime) CleanupPreparedLightVM(context.Context, lightvm.PreparedLightVM) error {
	return nil
}

func (f *fleetCoverageRuntime) StopQEMULightVM(_ context.Context, id string) error {
	if f.stopErr != nil {
		return f.stopErr
	}
	if !f.stopLeavesRunning {
		f.running[id] = false
	}
	return nil
}

func (f *fleetCoverageRuntime) CleanupStoppedLightVM(context.Context, string) error {
	return f.cleanupErr
}

func (f *fleetCoverageRuntime) RunState(_ context.Context, id string) (string, error) {
	if f.running[id] {
		return "running", nil
	}
	return "", nil
}

func (f *fleetCoverageRuntime) RunningLightVM(id string) bool { return f.running[id] }

func (f *fleetCoverageRuntime) LightVMConsoleSocket(string, int64) string { return "" }

func (f *fleetCoverageRuntime) LightVMMetrics(id string) (qemu.Metrics, error) {
	return qemu.Metrics{Running: f.running[id]}, nil
}

func (f *fleetCoverageRuntime) LightVMBlockStats(context.Context, string) ([]qemu.BlockDeviceStats, error) {
	return nil, nil
}

type fleetCoverageDiskProvisioner struct {
	created []string
	deleted []string
	err     error
}

func (f *fleetCoverageDiskProvisioner) CreateThinVolume(_ context.Context, _, _, name string, _ int) error {
	if f.err != nil {
		return f.err
	}
	f.created = append(f.created, name)
	return nil
}

func (f *fleetCoverageDiskProvisioner) DeleteThinVolume(_ context.Context, _, name string) error {
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, name)
	return nil
}

func (f *fleetCoverageDiskProvisioner) ListThinVolumes(context.Context, string, string) ([]host.ThinVolume, error) {
	return nil, nil
}

type fleetCoverageInterfaceRuntime struct {
	deleted []uint32
	err     error
}

func (f *fleetCoverageInterfaceRuntime) CreateVhostUser(_ context.Context, name, _ string, _ uint32) (string, uint32, error) {
	if f.err != nil {
		return "", 0, f.err
	}
	return "/run/vpp/" + name + ".sock", 7, nil
}

func (f *fleetCoverageInterfaceRuntime) DeleteVhostUser(_ context.Context, index uint32) error {
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, index)
	return nil
}

func (f *fleetCoverageInterfaceRuntime) SetInterfaceRouteTable(context.Context, uint32, bool, uint32) error {
	return nil
}

type fleetCoverageACLRuntime struct {
	ingress []uint32
	egress  []uint32
	err     error
}

func (f *fleetCoverageACLRuntime) EnsureVPPACL(context.Context, int64, []store.ACLRule) (uint32, error) {
	return 1, nil
}
func (f *fleetCoverageACLRuntime) DeleteVPPACL(context.Context, uint32) error { return nil }
func (f *fleetCoverageACLRuntime) SetInterfaceACLs(_ context.Context, _ uint32, ingress, egress []uint32) error {
	if f.err != nil {
		return f.err
	}
	f.ingress = ingress
	f.egress = egress
	return nil
}
func (f *fleetCoverageACLRuntime) EnsureRouteTable(context.Context, uint32, bool, string) error {
	return nil
}
func (f *fleetCoverageACLRuntime) DeleteRouteTable(context.Context, uint32, bool) error {
	return nil
}
func (f *fleetCoverageACLRuntime) SetInterfaceRouteTable(context.Context, uint32, bool, uint32) error {
	return nil
}
func (f *fleetCoverageACLRuntime) AddRoute(context.Context, uint32, bool, string, string, string, uint32, uint32) error {
	return nil
}
func (f *fleetCoverageACLRuntime) AddRouteSpec(context.Context, host.RouteSpec) error { return nil }
func (f *fleetCoverageACLRuntime) DeleteRoute(context.Context, uint32, bool, string) error {
	return nil
}
func (f *fleetCoverageACLRuntime) DumpFIBRoutes(context.Context, uint32, bool) ([]host.FIBRoute, error) {
	return nil, nil
}

type fleetCoverageGuard struct {
	epoch uint64
	ready bool
}

func (g fleetCoverageGuard) Epoch() uint64 { return g.epoch }
func (g fleetCoverageGuard) CanProvision(epoch uint64) bool {
	return g.ready && epoch != 0 && epoch == g.epoch
}

func newFleetCoverageGateway(t *testing.T, withResources bool) (
	*store.Store,
	*fleetController,
	*fleetCoverageRuntime,
	*fleetCoverageDiskProvisioner,
	*fleetCoverageInterfaceRuntime,
	*fleetCoverageACLRuntime,
	store.LightVMTemplateVersion,
	store.LightVMTemplate,
	store.LightVMGroup,
) {
	t.Helper()
	st, kernel, initramfs := openCoverageGatewayStore(t)
	ctx := context.Background()
	spec := coverageProtoSpecSpec(kernel.ID, initramfs.ID)
	var backendID, networkID, ingressID, egressID int64
	if withResources {
		backend, err := st.CreateStorageBackend(ctx, store.StorageBackend{
			Name: "coverage", Driver: "lvm-thin", Config: store.StorageBackendConfig{VG: "vg0", ThinPool: "pool"},
		})
		if err != nil {
			t.Fatal(err)
		}
		backendID = backend.ID
		network, err := st.CreateNetwork(ctx, store.Network{Name: "coverage-net", BridgeDomainID: 900})
		if err != nil {
			t.Fatal(err)
		}
		networkID = network.ID
		ingress, err := st.CreateACL(ctx, store.ACL{Name: "ingress", Rules: []store.ACLRule{{Action: "permit"}}})
		if err != nil {
			t.Fatal(err)
		}
		egress, err := st.CreateACL(ctx, store.ACL{Name: "egress", Rules: []store.ACLRule{{Action: "permit"}}})
		if err != nil {
			t.Fatal(err)
		}
		ingressID, egressID = ingress.ID, egress.ID
		throttleID := int64(0)
		spec.Disks = []store.LightVMTemplateDisk{{StorageBackendID: backendID, SizeGB: 5, Serial: "data"}}
		if spec.Disks[0].ThrottleClassID != nil {
			throttleID = *spec.Disks[0].ThrottleClassID
		}
		spec.Interfaces = []store.LightVMTemplateInterface{{NetworkID: networkID, IngressACLIDs: []int64{ingressID}, EgressACLIDs: []int64{egressID}}}
		_ = throttleID
	}
	template, version, err := st.CreateLightVMTemplate(ctx, "fleet-template", "", spec)
	if err != nil {
		t.Fatal(err)
	}
	group, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "fleet-group", TemplateVersionID: version.ID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &fleetCoverageRuntime{running: map[string]bool{}}
	disks := &fleetCoverageDiskProvisioner{}
	ifaces := &fleetCoverageInterfaceRuntime{}
	acls := &fleetCoverageACLRuntime{}
	gw, err := New(st, coverageGatewayReadiness{ready: true},
		WithLightVMRuntime(runtime), WithDiskProvisioner(disks), WithInterfaceRuntime(ifaces), WithACLRuntime(acls),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)
	controller, ok := gw.fleetController.(*fleetController)
	if !ok {
		t.Fatal("gateway fleet controller has unexpected type")
	}
	return st, controller, runtime, disks, ifaces, acls, version, template, group
}

func coverageProtoSpecSpec(kernelID, initramfsID int64) store.LightVMTemplateSpec {
	return store.LightVMTemplateSpec{
		VCPUs: 2, MemoryMB: 1024, KernelID: kernelID, InitramfsID: initramfsID,
		Image: coverageTemplateImage, ExecutablePath: "/bin/app", Append: "console=hvc0",
	}
}

func TestFleetControllerLifecycleWithOwnedResources(t *testing.T) {
	ctx := context.Background()
	st, controller, runtime, disks, ifaces, acls, _, template, group := newFleetCoverageGateway(t, true)
	guard := fleetCoverageGuard{epoch: 7, ready: true}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("reconcile create: %v", err)
	}
	members, err := st.ListGroupMembers(ctx, group.ID)
	if err != nil || len(members) != 1 || members[0].State != "active" {
		t.Fatalf("members = %+v, err = %v", members, err)
	}
	vm, err := st.GetLightVMByGroupMemberID(ctx, members[0].ID)
	if err != nil || !runtime.RunningLightVM(vm.ID) || len(vm.Disks) != 1 || vm.Disks[0].Serial != "data" {
		t.Fatalf("member vm = %+v, err = %v", vm, err)
	}
	ownedDisks, err := st.ListDisksByGroupMemberID(ctx, members[0].ID)
	if err != nil || len(ownedDisks) != 1 || len(disks.created) != 1 {
		t.Fatalf("owned disks = %+v, err = %v, provisioned = %+v", ownedDisks, err, disks.created)
	}
	ownedInterfaces, err := st.ListInterfacesByGroupMemberID(ctx, members[0].ID)
	if err != nil || len(ownedInterfaces) != 1 || len(ifaces.deleted) != 0 {
		t.Fatalf("owned interfaces = %+v, err = %v", ownedInterfaces, err)
	}
	if len(acls.ingress) != 1 || len(acls.egress) != 1 {
		t.Fatalf("applied ACLs = %+v / %+v", acls.ingress, acls.egress)
	}

	if err := st.SetGroupMemberDesiredState(ctx, members[0].ID, store.DesiredStopped); err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("reconcile stop: %v", err)
	}
	if runtime.RunningLightVM(vm.ID) {
		t.Fatal("member LightVM still running after desired stopped")
	}
	if err := st.SetGroupMemberDesiredState(ctx, members[0].ID, store.DesiredRunning); err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("reconcile start: %v", err)
	}
	if !runtime.RunningLightVM(vm.ID) {
		t.Fatal("member LightVM was not restarted")
	}

	zero := uint32(0)
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: &zero}); err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("reconcile scale-in: %v", err)
	}
	members, err = st.ListGroupMembers(ctx, group.ID)
	if err != nil || len(members) != 0 {
		t.Fatalf("members after scale-in = %+v, err = %v", members, err)
	}
	if len(disks.deleted) != 1 || len(ifaces.deleted) != 1 {
		t.Fatalf("deleted disk/interface = %+v / %+v", disks.deleted, ifaces.deleted)
	}
	if template.ID == 0 {
		t.Fatal("template missing")
	}
}

func TestFleetControllerPausedGuardAndFailurePaths(t *testing.T) {
	ctx := context.Background()
	st, controller, runtime, _, _, _, version, _, group := newFleetCoverageGateway(t, false)
	guard := fleetCoverageGuard{epoch: 3, ready: true}

	if err := controller.reconcileGroup(ctx, guard, guard.Epoch(), 999, func() *int { b := 10; return &b }()); err == nil {
		t.Fatal("missing group reconcile succeeded")
	}
	if err := controller.reconcileGroup(ctx, guard, guard.Epoch(), group.ID, func() *int { b := 10; return &b }()); err != nil {
		t.Fatalf("reconcile group: %v", err)
	}
	members, _ := st.ListGroupMembers(ctx, group.ID)
	if len(members) != 1 {
		t.Fatalf("members = %+v", members)
	}
	// Pausing prevents new members and starts while cleanup continues.
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{Paused: boolPointer(true)}); err != nil {
		t.Fatal(err)
	}
	vm, err := st.GetLightVMByGroupMemberID(ctx, members[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	runtime.running[vm.ID] = false
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("paused reconcile: %v", err)
	}
	if runtime.RunningLightVM(vm.ID) {
		t.Fatal("paused group started a stopped member")
	}
	if err := controller.reconcileActive(ctx, members[0], nil, 0, false); err != nil {
		t.Fatalf("reconcile active without provisioning guard: %v", err)
	}

	// Start failures are recorded and backed off.
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{Paused: boolPointer(false)}); err != nil {
		t.Fatal(err)
	}
	runtime.startErr = errors.New("start failed")
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("failed start reconcile: %v", err)
	}
	memberAfter, err := st.GetGroupMember(ctx, members[0].ID)
	if err != nil || memberAfter.RestartAttempts == 0 || memberAfter.LastError == "" {
		t.Fatalf("member after start failure = %+v, err = %v", memberAfter, err)
	}
	runtime.startErr = nil
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("recover start reconcile: %v", err)
	}
	if !runtime.RunningLightVM(vm.ID) {
		t.Fatal("member LightVM did not recover after start failure")
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("clear backoff reconcile: %v", err)
	}
	memberAfter, _ = st.GetGroupMember(ctx, members[0].ID)
	if memberAfter.RestartAttempts != 0 || memberAfter.LastError != "" {
		t.Fatalf("recovered member = %+v", memberAfter)
	}

	// Stop failures during scale-in cleanup.
	runtime.stopErr = errors.New("stop failed")
	runtime.stopLeavesRunning = true
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: uint32Pointer(0)}); err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("stop failure reconcile: %v", err)
	}
	members, _ = st.ListGroupMembers(ctx, group.ID)
	if len(members) != 1 {
		t.Fatalf("member should remain after stop failure: %+v", members)
	}
	// Force cleanup fails when QEMU is still running.
	if _, _, err := st.SetLightVMGroupDeleting(ctx, group.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("force deleting reconcile: %v", err)
	}
	members, _ = st.ListGroupMembers(ctx, group.ID)
	if len(members) != 1 {
		t.Fatalf("member should remain while forced QEMU still running: %+v", members)
	}
	runtime.stopErr = nil
	runtime.stopLeavesRunning = false
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("deleting cleanup reconcile: %v", err)
	}
	if _, err := st.GetLightVMGroup(ctx, group.ID); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("group after deleting cleanup error = %v", err)
	}

	// A missing runtime service makes fleet reconciliation a no-op.
	nilRuntime := &fleetController{store: st, wake: make(chan struct{}, 1)}
	if err := nilRuntime.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("nil lightvms reconcile error = %v", err)
	}
	if nilRuntime.canProvision(nil, 1) || nilRuntime.canProvision(guard, 0) || !nilRuntime.canProvision(guard, 3) {
		t.Fatal("canProvision guard checks failed")
	}
	nilRuntime.WakeFleet()
	nilRuntime.WakeFleet()
	if len(nilRuntime.FleetWake()) != 1 {
		t.Fatal("WakeFleet did not coalesce")
	}

	// A group with no provisioning permission and no members stays empty.
	paused := true
	emptyGroup, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "guardless", TemplateVersionID: version.ID, DesiredCount: 1, Paused: paused,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatal(err)
	}
	guardless, err := st.GetLightVMGroup(ctx, emptyGroup.ID)
	if err != nil || len(guardless.Members) != 0 {
		t.Fatalf("paused group members = %+v, err = %v", guardless, err)
	}
	if status.Code(status.Error(codes.Aborted, "x")) != codes.Aborted {
		t.Fatal("status sanity check failed")
	}
}

func TestFleetControllerProvisionFailureAndHelpers(t *testing.T) {
	ctx := context.Background()
	st, kernel, initramfs := openCoverageGatewayStore(t)
	spec := coverageProtoSpecSpec(kernel.ID, initramfs.ID)
	// Disks require a disk service; omitting it triggers provision backoff.
	spec.Disks = []store.LightVMTemplateDisk{{StorageBackendID: 1, SizeGB: 5}}
	template, version, err := st.CreateLightVMTemplate(ctx, "fail-template", "", spec)
	if err != nil {
		t.Fatal(err)
	}
	group, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "fail-group", TemplateVersionID: version.ID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := &fleetCoverageRuntime{running: map[string]bool{}}
	gw, err := New(st, coverageGatewayReadiness{ready: true}, WithLightVMRuntime(runtime))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)
	controller := gw.fleetController.(*fleetController)
	guard := fleetCoverageGuard{epoch: 1, ready: true}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("provision failure reconcile: %v", err)
	}
	members, _ := st.ListGroupMembers(ctx, group.ID)
	if len(members) != 1 || members[0].State != "provisioning" || members[0].RetryAttempts != 1 {
		t.Fatalf("failed provision member = %+v", members)
	}
	// Retry backoff blocks another attempt until NextRetryAt.
	if !members[0].NextRetryAt.After(time.Now()) {
		t.Fatalf("member NextRetryAt = %s", members[0].NextRetryAt)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberRetry(ctx, members[0].ID, 0, time.Time{}, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteGroupMember(ctx, members[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: uint32Pointer(0)}); err != nil {
		t.Fatal(err)
	}
	if template.ID == 0 {
		t.Fatal("template missing")
	}

	// Helpers and direct cleanup branches.
	if got := backoffDelay(0); got != fleetStartBackoff {
		t.Fatalf("backoffDelay(0) = %s", got)
	}
	if got := backoffDelay(1); got != fleetStartBackoff {
		t.Fatalf("backoffDelay(1) = %s", got)
	}
	if got := backoffDelay(20); got != fleetMaxBackoff {
		t.Fatalf("backoffDelay(20) = %s", got)
	}
	longName := memberName(strings.Repeat("group-", 12))
	if len(longName) != 49 || !strings.Contains(longName, "-") {
		t.Fatalf("long memberName = %q", longName)
	}
	if name := resourceName(longName, "d", 1); len(name) > 55 {
		t.Fatalf("resourceName = %q", name)
	}
	if len(randomSuffix()) != 4 {
		t.Fatal("randomSuffix length")
	}

	// cleanupMember: missing LightVM removes member and owned resources.
	member, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "cleanup-member", version.ID, version.Version, "running")
	if err != nil || !created {
		// Desired count is 0 now; restore room for the cleanup test.
		if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: uint32Pointer(1)}); err != nil {
			t.Fatal(err)
		}
		member, created, err = st.CreateGroupMemberIntent(ctx, group.ID, "cleanup-member", version.ID, version.Version, "running")
		if err != nil || !created {
			t.Fatalf("cleanup member intent = %+v, created=%v, err=%v", member, created, err)
		}
	}
	if err := controller.cleanupMember(ctx, member, false); err != nil {
		t.Fatalf("cleanup missing member: %v", err)
	}
	if _, err := st.GetGroupMember(ctx, member.ID); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("cleanup member lookup error = %v", err)
	}

	// cleanupMember stop/delete failure branches.
	member2, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "cleanup-member-2", version.ID, version.Version, "running")
	if err != nil || !created {
		t.Fatalf("cleanup member2 intent = %v created=%v err=%v", member2, created, err)
	}
	vm, err := st.CreateLightVM(ctx, store.LightVM{
		Name: "cleanup-vm", VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: coverageTemplateImage, GroupMemberID: &member2.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.running[vm.ID] = true
	runtime.stopErr = errors.New("stop error")
	if err := controller.cleanupMember(ctx, member2, false); err == nil {
		t.Fatal("cleanup should return stop error")
	}
	if err := controller.cleanupMember(ctx, member2, true); err == nil {
		t.Fatal("force cleanup should complain about running QEMU")
	}
	runtime.stopErr = nil
	runtime.stopLeavesRunning = true
	if err := controller.cleanupMember(ctx, member2, false); err == nil {
		t.Fatal("cleanup should fail while QEMU remains running")
	}
	runtime.stopLeavesRunning = false
	runtime.cleanupErr = errors.New("cleanup error")
	if err := controller.cleanupMember(ctx, member2, false); err == nil {
		t.Fatal("cleanup should return cleanup error")
	}
	if err := controller.cleanupMember(ctx, member2, true); err != nil {
		t.Fatalf("force cleanup with orphan: %v", err)
	}
	if stored, err := st.GetLightVM(ctx, vm.ID); err != nil || stored.GroupMemberID != nil {
		t.Fatalf("orphan lightvm = %+v, err = %v", stored, err)
	}
	if err := st.DeleteLightVM(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}

	// cleanupOwnedResources unlinks resources when services are absent.
	disk, err := st.CreateDisk(ctx, store.Disk{Name: "owned-disk", SizeGB: 1, VG: "vg0", ThinPool: "pool"})
	if err != nil {
		t.Fatal(err)
	}
	network, err := st.CreateNetwork(ctx, store.Network{Name: "owned-net", BridgeDomainID: 901})
	if err != nil {
		t.Fatal(err)
	}
	iface, err := st.CreateInterface(ctx, store.VirtualInterface{Name: "owned-iface", NetworkID: network.ID})
	if err != nil {
		t.Fatal(err)
	}
	member3, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "cleanup-member-3", version.ID, version.Version, "running")
	if err != nil || !created {
		t.Fatalf("cleanup member3 intent = %v created=%v err=%v", member3, created, err)
	}
	if err := st.SetDiskGroupMember(ctx, disk.ID, &member3.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetInterfaceGroupMember(ctx, iface.ID, &member3.ID); err != nil {
		t.Fatal(err)
	}
	noServices := &fleetController{store: st, lightvms: controller.lightvms}
	if err := noServices.cleanupOwnedResources(ctx, member3.ID, member3.ID, false); err != nil {
		t.Fatalf("cleanup resources without services: %v", err)
	}
	if disks, _ := st.ListDisksByGroupMemberID(ctx, member3.ID); len(disks) != 0 {
		t.Fatalf("disk still owned: %+v", disks)
	}
	if interfaces, _ := st.ListInterfacesByGroupMemberID(ctx, member3.ID); len(interfaces) != 0 {
		t.Fatalf("interface still owned: %+v", interfaces)
	}
	if err := st.DeleteGroupMember(ctx, member3.ID); err != nil {
		t.Fatal(err)
	}
}

func TestFleetControllerAdditionalBranches(t *testing.T) {
	ctx := context.Background()
	st, controller, runtime, _, ifaces, _, version, _, group := newFleetCoverageGateway(t, false)
	guard := fleetCoverageGuard{epoch: 2, ready: true}

	// Closed store surfaces a list-groups error.
	closedSt, err := store.Open(filepath.Join(t.TempDir(), "closed-fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closedSt.Close(); err != nil {
		t.Fatal(err)
	}
	closedController := &fleetController{store: closedSt, lightvms: controller.lightvms, wake: make(chan struct{}, 1)}
	if err := closedController.ReconcileFleet(ctx, guard); err == nil {
		t.Fatal("closed store ReconcileFleet succeeded")
	}

	// Active member without a LightVM returns to provisioning.
	missingMember, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "missing-vm", version.ID, 1, "running")
	if err != nil || !created {
		t.Fatalf("missing member intent = %+v created=%v err=%v", missingMember, created, err)
	}
	if err := st.SetGroupMemberState(ctx, missingMember.ID, "active"); err != nil {
		t.Fatal(err)
	}
	if err := controller.reconcileActive(ctx, missingMember, guard, guard.Epoch(), true); err != nil {
		t.Fatalf("reconcile active missing vm: %v", err)
	}
	updatedMember, _ := st.GetGroupMember(ctx, missingMember.ID)
	if updatedMember.State != "provisioning" {
		t.Fatalf("missing-vm member state = %q", updatedMember.State)
	}

	// Direct provisioning helpers and throttle-class branch.
	throttleID := int64(9)
	if _, err := controller.createOwnedDisk(ctx, missingMember.ID, "bad-disk", store.LightVMTemplateDisk{
		StorageBackendID: 999, SizeGB: 1, ThrottleClassID: &throttleID,
	}); err == nil {
		t.Fatal("disk creation for missing backend succeeded")
	}
	if name := resourceName(strings.Repeat("a", 60), "d", 1); len(name) != 55 {
		t.Fatalf("truncated resource name = %q", name)
	}
	specWithInterface := coverageProtoSpecSpec(0, 0)
	_ = specWithInterface

	// Reconcile with VM failures: stop error, and state repair.
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: uint32Pointer(2)}); err != nil {
		t.Fatal(err)
	}
	stopMember, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "stop-member", version.ID, 1, "running")
	if err != nil || !created {
		t.Fatalf("stop member intent = %+v created=%v err=%v", stopMember, created, err)
	}
	kernelID := version.Spec.KernelID
	initramfsID := version.Spec.InitramfsID
	stopVM, err := st.CreateLightVM(ctx, store.LightVM{
		Name: "stop-member-vm", VCPUs: 2, MemoryMB: 1024, KernelID: kernelID, InitramfsID: initramfsID,
		Image: coverageTemplateImage, GroupMemberID: &stopMember.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime.running[stopVM.ID] = true
	if err := st.SetGroupMemberDesiredState(ctx, stopMember.ID, store.DesiredStopped); err != nil {
		t.Fatal(err)
	}
	runtime.stopErr = errors.New("stop failed")
	if err := controller.reconcileActive(ctx, stopMember, guard, guard.Epoch(), true); err == nil {
		// Reload member so desired_state reflects the stored stopped state.
		stopMember, _ = st.GetGroupMember(ctx, stopMember.ID)
		if err := controller.reconcileActive(ctx, stopMember, guard, guard.Epoch(), true); err == nil {
			t.Fatal("reconcileActive did not return stop error")
		}
	}
	runtime.stopErr = nil
	runtime.stopLeavesRunning = false
	runtime.running[stopVM.ID] = false
	if err := st.SetGroupMemberState(ctx, stopMember.ID, "provisioning"); err != nil {
		t.Fatal(err)
	}
	stopMember, _ = st.GetGroupMember(ctx, stopMember.ID)
	if err := controller.reconcileActive(ctx, stopMember, guard, guard.Epoch(), true); err != nil {
		t.Fatalf("reconcile active repair: %v", err)
	}
	stopMember, _ = st.GetGroupMember(ctx, stopMember.ID)
	if stopMember.State != "active" {
		t.Fatalf("repaired member state = %q", stopMember.State)
	}

	// Owned resource cleanup errors and forced unlink.
	network, err := st.CreateNetwork(ctx, store.Network{Name: "cleanup-net", BridgeDomainID: 905})
	if err != nil {
		t.Fatal(err)
	}
	iface, err := st.CreateInterface(ctx, store.VirtualInterface{Name: "cleanup-iface", NetworkID: network.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetInterfaceGroupMember(ctx, iface.ID, &stopMember.ID); err != nil {
		t.Fatal(err)
	}
	originalInterfaces := controller.interfaces
	controller.interfaces = &interfaceService{
		store: st, attachments: ifaces, readiness: coverageGatewayReadiness{ready: false},
		resourceMu: &sync.Mutex{}, runMu: &sync.Mutex{},
	}
	if err := controller.cleanupOwnedResources(ctx, stopMember.ID, stopMember.ID, false); err == nil {
		t.Fatal("cleanup interface error expected")
	}
	if err := controller.cleanupOwnedResources(ctx, stopMember.ID, stopMember.ID, true); err != nil {
		t.Fatalf("forced interface cleanup: %v", err)
	}
	if list, _ := st.ListInterfacesByGroupMemberID(ctx, stopMember.ID); len(list) != 0 {
		t.Fatalf("interface still owned after force cleanup: %+v", list)
	}
	controller.interfaces = originalInterfaces

	disk, err := st.CreateDisk(ctx, store.Disk{Name: "cleanup-disk", SizeGB: 1, VG: "vg0", ThinPool: "pool"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDiskGroupMember(ctx, disk.ID, &stopMember.ID); err != nil {
		t.Fatal(err)
	}
	originalDisks := controller.disks
	controller.disks = &diskService{
		store: st, runtime: &fleetCoverageDiskProvisioner{err: errors.New("disk delete failed")},
		readiness: coverageGatewayReadiness{ready: true}, mu: &sync.Mutex{},
	}
	if err := controller.cleanupOwnedResources(ctx, stopMember.ID, stopMember.ID, false); err == nil {
		t.Fatal("cleanup disk error expected")
	}
	if err := controller.cleanupOwnedResources(ctx, stopMember.ID, stopMember.ID, true); err != nil {
		t.Fatalf("forced disk cleanup: %v", err)
	}
	if list, _ := st.ListDisksByGroupMemberID(ctx, stopMember.ID); len(list) != 0 {
		t.Fatalf("disk still owned after force cleanup: %+v", list)
	}
	controller.disks = originalDisks

	// Interface creation with a missing ACL and with the interface service absent.
	badSpec := coverageProtoSpecSpec(kernelID, initramfsID)
	badSpec.Interfaces = []store.LightVMTemplateInterface{{NetworkID: network.ID, IngressACLIDs: []int64{999}}}
	_, badVersion, err := st.CreateLightVMTemplate(ctx, "bad-interface", "", badSpec)
	if err != nil {
		t.Fatal(err)
	}
	badGroup, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "bad-interface-group", TemplateVersionID: badVersion.ID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("bad interface reconcile: %v", err)
	}
	badMembers, _ := st.ListGroupMembers(ctx, badGroup.ID)
	if len(badMembers) != 1 || badMembers[0].State != "provisioning" {
		t.Fatalf("bad interface members = %+v", badMembers)
	}

	missingServiceSpec := coverageProtoSpecSpec(kernelID, initramfsID)
	missingServiceSpec.Interfaces = []store.LightVMTemplateInterface{{NetworkID: network.ID}}
	_, missingVersion, err := st.CreateLightVMTemplate(ctx, "missing-interface-service", "", missingServiceSpec)
	if err != nil {
		t.Fatal(err)
	}
	missingGroup, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "missing-interface-group", TemplateVersionID: missingVersion.ID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	controller.interfaces = nil
	if err := controller.ReconcileFleet(ctx, guard); err != nil {
		t.Fatalf("missing interface service reconcile: %v", err)
	}
	controller.interfaces = originalInterfaces
	missingMembers, _ := st.ListGroupMembers(ctx, missingGroup.ID)
	if len(missingMembers) != 1 || missingMembers[0].State != "provisioning" {
		t.Fatalf("missing interface service members = %+v", missingMembers)
	}
}

func uint32Pointer(value uint32) *uint32 { return &value }

// silence unused import if fleet interface assertions are compiled.
var _ fleet.Guard = fleetCoverageGuard{}
var _ fleet.Reconciler = (*fleetController)(nil)
