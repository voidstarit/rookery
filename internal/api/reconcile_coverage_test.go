package api

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"github.com/voidstarit/rookery/internal/store"
)

func TestReconcileInfrastructureWithoutVPPRuntimeMarksFleetReady(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "reconcile-empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	server := &Server{store: st, logger: zerolog.Nop()}
	if err := server.reconcileInfrastructure(ctx); err != nil {
		t.Fatalf("reconcileInfrastructure: %v", err)
	}
	if !server.fleetReady.Load() || server.fleetEpoch.Load() != 1 {
		t.Fatalf("fleet guard after success: ready=%v epoch=%d", server.fleetReady.Load(), server.fleetEpoch.Load())
	}
}

func TestReconcileAndAutostartSkipGroupMembers(t *testing.T) {
	ctx := context.Background()
	controller := &reconcileLightVMController{running: map[string]bool{}}
	server, st, seed := newReconcileTestServer(t, controller)
	spec := store.LightVMTemplateSpec{
		VCPUs: 1, MemoryMB: 128, KernelID: seed.KernelID, InitramfsID: seed.InitramfsID,
		Image: "example.test/rootfs@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	_, version, err := st.CreateLightVMTemplate(ctx, "reconcile-template", "", spec)
	if err != nil {
		t.Fatal(err)
	}
	group, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "reconcile-group", TemplateVersionID: version.ID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	member, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "reconcile-member", version.ID, 1, "running")
	if err != nil || !created {
		t.Fatalf("member intent = %+v created=%v err=%v", member, created, err)
	}
	memberVM, err := st.CreateLightVM(ctx, store.LightVM{
		Name: "reconcile-member-vm", VCPUs: 1, MemoryMB: 128,
		KernelID: seed.KernelID, InitramfsID: seed.InitramfsID,
		Image: spec.Image, GroupMemberID: &member.ID, DesiredState: store.DesiredRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetLightVMStatus(ctx, memberVM.ID, store.StatusRunning); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetLightVMDesiredState(ctx, seed.ID, store.DesiredStopped); err != nil {
		t.Fatal(err)
	}
	controller.running[memberVM.ID] = false
	if err := server.reconcileLightVMStatuses(ctx); err != nil {
		t.Fatalf("reconcileLightVMStatuses: %v", err)
	}
	server.autostartLightVMs(ctx)
	if controller.started != 0 || controller.stopped != 0 {
		t.Fatalf("group member was touched: started=%d stopped=%d", controller.started, controller.stopped)
	}
}
