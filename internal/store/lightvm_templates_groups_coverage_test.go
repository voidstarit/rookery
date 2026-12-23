package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/voidstarit/rookery/internal/store"
)

func fullLightVMTemplateSpec(kernelID, initramfsID int64) store.LightVMTemplateSpec {
	throttleID := int64(1)
	return store.LightVMTemplateSpec{
		VCPUs: 2, MemoryMB: 1024, CgroupClass: "default", KernelID: kernelID, InitramfsID: initramfsID,
		Image:            "example.test/rootfs@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Env:              []store.LightVMEnvVar{{Name: "A", Value: "B"}},
		ExecutablePath:   "/bin/app",
		ExecutableArgs:   []string{"--flag"},
		ExecutableScript: "#!/bin/sh\n",
		Append:           "console=hvc0",
		ConsoleEnabled:   true,
		Consoles:         []store.LightVMConsole{{Name: "console", PortName: "org.test.console"}},
		VirtioFSShares:   []store.LightVMVirtioFSShare{{HostPath: "/tmp/share", Tag: "share", ReadOnly: true}},
		Disks: []store.LightVMTemplateDisk{
			{StorageBackendID: 1, SizeGB: 10, ThrottleClassID: &throttleID, Serial: "data"},
		},
		Interfaces: []store.LightVMTemplateInterface{
			{NetworkID: 1, IngressACLIDs: []int64{1}, EgressACLIDs: []int64{2}},
		},
	}
}

func TestLightVMTemplateStoreCoverage(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	kernel := createKernel(t, st, "coverage-vmlinuz")
	initramfs := createInitramfs(t, st, "coverage-initramfs")

	empty, err := st.ListLightVMTemplates(ctx)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty templates = %+v, err = %v", empty, err)
	}
	if _, err := st.GetLightVMTemplate(ctx, 999); !errors.Is(err, store.ErrLightVMTemplateNotFound) {
		t.Fatalf("missing template error = %v", err)
	}
	if _, _, err := st.CreateLightVMTemplate(ctx, "empty", "", testLightVMTemplateSpec()); err != nil {
		t.Fatalf("create minimal template: %v", err)
	}
	if _, _, err := st.CreateLightVMTemplate(ctx, "empty", "", testLightVMTemplateSpec()); !errors.Is(err, store.ErrLightVMTemplateNameTaken) {
		t.Fatalf("duplicate template error = %v", err)
	}
	other, _, err := st.CreateLightVMTemplate(ctx, "other", "other", testLightVMTemplateSpec())
	if err != nil {
		t.Fatalf("create other template: %v", err)
	}
	if _, err := st.UpdateLightVMTemplateMetadata(ctx, other.ID, "empty", "duplicate"); !errors.Is(err, store.ErrLightVMTemplateNameTaken) {
		t.Fatalf("rename duplicate error = %v", err)
	}
	renamed, err := st.UpdateLightVMTemplateMetadata(ctx, other.ID, "renamed", "changed")
	if err != nil || renamed.Name != "renamed" || renamed.Description != "changed" {
		t.Fatalf("renamed template = %+v, err = %v", renamed, err)
	}
	if _, err := st.UpdateLightVMTemplateMetadata(ctx, 999, "x", "y"); !errors.Is(err, store.ErrLightVMTemplateNotFound) {
		t.Fatalf("update missing template error = %v", err)
	}

	full := fullLightVMTemplateSpec(kernel.ID, initramfs.ID)
	created, version, err := st.CreateLightVMTemplate(ctx, "full", "full spec", full)
	if err != nil {
		t.Fatalf("create full template: %v", err)
	}
	storedVersion, err := st.GetLightVMTemplateVersionByID(ctx, version.ID)
	if err != nil {
		t.Fatalf("get full version: %v", err)
	}
	if storedVersion.Spec.CgroupClass != "default" || storedVersion.Spec.Append != "console=hvc0" ||
		len(storedVersion.Spec.Disks) != 1 || storedVersion.Spec.Disks[0].ThrottleClassID == nil ||
		len(storedVersion.Spec.Interfaces) != 1 || len(storedVersion.Spec.VirtioFSShares) != 1 ||
		len(storedVersion.Spec.Env) != 1 || len(storedVersion.Spec.ExecutableArgs) != 1 {
		t.Fatalf("stored full spec = %+v", storedVersion.Spec)
	}
	summary, err := st.ListLightVMTemplateVersions(ctx, created.ID)
	if err != nil || len(summary) != 1 || summary[0].DiskCount != 1 || summary[0].InterfaceCount != 1 {
		t.Fatalf("template version summaries = %+v, err = %v", summary, err)
	}
	secondSpec := full
	secondSpec.VCPUs = 4
	if _, err := st.CreateLightVMTemplateVersion(ctx, created.ID, secondSpec); err != nil {
		t.Fatalf("create second version: %v", err)
	}
	list, err := st.ListLightVMTemplates(ctx)
	if err != nil || len(list) != 3 {
		t.Fatalf("templates = %+v, err = %v", list, err)
	}
	for _, template := range list {
		if template.ID == created.ID && template.VersionCount != 2 {
			t.Fatalf("full template version count = %d", template.VersionCount)
		}
	}

	if _, err := st.CreateLightVMTemplateVersion(ctx, 999, full); !errors.Is(err, store.ErrLightVMTemplateNotFound) {
		t.Fatalf("version for missing template error = %v", err)
	}
	if _, err := st.GetLightVMTemplateVersionByID(ctx, 999); !errors.Is(err, store.ErrLightVMTemplateVersionNotFound) {
		t.Fatalf("missing version error = %v", err)
	}
	if _, err := st.ListLightVMTemplateVersions(ctx, 999); !errors.Is(err, store.ErrLightVMTemplateNotFound) {
		t.Fatalf("list versions for missing template error = %v", err)
	}
	if err := st.DeleteLightVMTemplate(ctx, 999); !errors.Is(err, store.ErrLightVMTemplateNotFound) {
		t.Fatalf("delete missing template error = %v", err)
	}
	if err := st.DeleteLightVMTemplate(ctx, other.ID); err != nil {
		t.Fatalf("delete template: %v", err)
	}
}

func TestLightVMGroupStoreCoverage(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	kernel := createKernel(t, st, "group-vmlinuz")
	initramfs := createInitramfs(t, st, "group-initramfs")
	spec := testLightVMTemplateSpec()
	spec.KernelID = kernel.ID
	spec.InitramfsID = initramfs.ID
	template, version, err := st.CreateLightVMTemplate(ctx, "group-template", "", spec)
	if err != nil {
		t.Fatal(err)
	}
	template2, version2, err := st.CreateLightVMTemplate(ctx, "other-template", "", spec)
	if err != nil {
		t.Fatal(err)
	}
	version3, err := st.CreateLightVMTemplateVersion(ctx, template.ID, spec)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.GetLightVMGroup(ctx, 999); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("missing group error = %v", err)
	}
	if _, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "bad", TemplateVersionID: 999,
	}); !errors.Is(err, store.ErrLightVMTemplateVersionNotFound) {
		t.Fatalf("group with missing version error = %v", err)
	}
	group, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "alpha", Description: "first", TemplateVersionID: version.ID, DesiredCount: 2, Paused: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "alpha", TemplateVersionID: version.ID,
	}); !errors.Is(err, store.ErrLightVMGroupNameTaken) {
		t.Fatalf("duplicate group name error = %v", err)
	}
	beta, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "beta", TemplateVersionID: version.ID, DesiredCount: 0,
	})
	if err != nil {
		t.Fatal(err)
	}

	groups, err := st.ListLightVMGroups(ctx)
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups = %+v, err = %v", groups, err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, 999, store.LightVMGroupUpdate{}); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("update missing group error = %v", err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{TemplateVersionID: &version2.ID}); !errors.Is(err, store.ErrLightVMTemplateVersionNotFound) {
		t.Fatalf("cross-template version update error = %v", err)
	}
	newName := "beta"
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{Name: &newName}); !errors.Is(err, store.ErrLightVMGroupNameTaken) {
		t.Fatalf("rename duplicate group error = %v", err)
	}
	newName = "alpha-renamed"
	newDescription := "updated"
	newDesired := uint32(1)
	unpaused := false
	updated, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{
		Name: &newName, Description: &newDescription, DesiredCount: &newDesired,
		Paused: &unpaused, TemplateVersionID: &version3.ID,
	})
	if err != nil || updated.Name != "alpha-renamed" || updated.DesiredCount != 1 || updated.Paused || updated.TemplateVersionID != version3.ID {
		t.Fatalf("updated group = %+v, err = %v", updated, err)
	}

	if err := st.UpdateGroupReconcile(ctx, group.ID, time.Now(), "err", 2, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("update reconcile: %v", err)
	}
	if err := st.UpdateGroupReconcile(ctx, 999, time.Now(), "", 0, time.Time{}); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("update missing reconcile error = %v", err)
	}

	if _, _, err := st.CreateGroupMemberIntent(ctx, group.ID, "bad", version3.ID, version3.Version, "paused"); err == nil {
		t.Fatal("invalid desired state accepted")
	}
	if _, _, err := st.CreateGroupMemberIntent(ctx, 999, "missing", version3.ID, version3.Version, "running"); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("missing group intent error = %v", err)
	}
	if _, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "wrong-version", version.ID, version.Version, "running"); err != nil || created {
		t.Fatalf("wrong version intent created=%v err=%v", created, err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{Paused: boolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "paused", version3.ID, version3.Version, "running"); err != nil || created {
		t.Fatalf("paused group intent created=%v err=%v", created, err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{Paused: boolPtr(false)}); err != nil {
		t.Fatal(err)
	}
	member, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "member-a", version3.ID, version3.Version, "running")
	if err != nil || !created || member.GroupID != group.ID {
		t.Fatalf("member = %+v, created=%v, err=%v", member, created, err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: uint32Ptr(2)}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "member-a", version3.ID, version3.Version, "running"); !errors.Is(err, store.ErrLightVMGroupMemberNameTaken) || created {
		t.Fatalf("duplicate member error = %v, created=%v", err, created)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.ID, store.LightVMGroupUpdate{DesiredCount: uint32Ptr(1)}); err != nil {
		t.Fatal(err)
	}
	if _, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "member-b", version3.ID, version3.Version, "running"); err != nil || created {
		t.Fatalf("over-capacity intent created=%v err=%v", created, err)
	}

	if _, err := st.GetGroupMember(ctx, 999); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("missing member error = %v", err)
	}
	if err := st.SetGroupMemberState(ctx, member.ID, "bogus"); err == nil {
		t.Fatal("invalid member state accepted")
	}
	if err := st.SetGroupMemberState(ctx, 999, "active"); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("missing member state error = %v", err)
	}
	if err := st.SetGroupMemberState(ctx, member.ID, "active"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberDesiredState(ctx, member.ID, "bogus"); err == nil {
		t.Fatal("invalid member desired state accepted")
	}
	if err := st.SetGroupMemberDesiredState(ctx, 999, "running"); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("missing member desired state error = %v", err)
	}
	if err := st.SetGroupMemberDesiredState(ctx, member.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberPower(ctx, member.ID, "", "bogus"); err == nil {
		t.Fatal("invalid member power accepted")
	}
	if err := st.SetGroupMemberPower(ctx, 999, "", "running"); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("missing member power error = %v", err)
	}
	if err := st.SetGroupMemberPower(ctx, member.ID, "00000000-0000-0000-0000-000000000000", "running"); !errors.Is(err, store.ErrLightVMNotFound) {
		t.Fatalf("missing member lightvm power error = %v", err)
	}
	if err := st.SetGroupMemberPower(ctx, member.ID, "", "running"); err != nil {
		t.Fatal(err)
	}

	vm, err := st.CreateLightVM(ctx, store.LightVM{
		Name: "member-vm", VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: spec.Image, GroupMemberID: &member.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberPower(ctx, member.ID, vm.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	updatedVM, err := st.GetLightVM(ctx, vm.ID)
	if err != nil || updatedVM.DesiredState != store.DesiredStopped || updatedVM.LifecycleGeneration == 0 || updatedVM.GroupName == "" {
		t.Fatalf("updated member vm = %+v, err = %v", updatedVM, err)
	}
	foundMember, err := st.GetGroupMemberByLightVMID(ctx, vm.ID)
	if err != nil || foundMember.ID != member.ID {
		t.Fatalf("member by lightvm = %+v, err = %v", foundMember, err)
	}
	plain, err := st.CreateLightVM(ctx, store.LightVM{
		Name: "plain-vm", VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: spec.Image,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetGroupMemberByLightVMID(ctx, plain.ID); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("unowned lightvm member error = %v", err)
	}
	if _, err := st.GetGroupMemberByLightVMID(ctx, "missing"); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("missing lightvm member error = %v", err)
	}
	if _, err := st.GetLightVMByGroupMemberID(ctx, 999); !errors.Is(err, store.ErrLightVMNotFound) {
		t.Fatalf("missing member lightvm error = %v", err)
	}
	if found, err := st.GetLightVMByGroupMemberID(ctx, member.ID); err != nil || found.ID != vm.ID {
		t.Fatalf("member lightvm = %+v, err = %v", found, err)
	}

	if err := st.SetGroupMemberRetry(ctx, member.ID, 1, time.Now(), "retry"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberRestart(ctx, member.ID, 1, time.Now(), "restart"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberCleanup(ctx, member.ID, 1, time.Now(), "cleanup"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberRetry(ctx, 999, 1, time.Now(), "x"); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("missing member retry error = %v", err)
	}

	disk := createDisk(t, st, "group-disk")
	network := createNetwork(t, st, "group-network")
	iface := createInterface(t, st, "group-iface", network.ID)
	if err := st.SetDiskGroupMember(ctx, disk.ID, &member.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SetInterfaceGroupMember(ctx, iface.ID, &member.ID); err != nil {
		t.Fatal(err)
	}
	disks, err := st.ListDisksByGroupMemberID(ctx, member.ID)
	if err != nil || len(disks) != 1 || disks[0].ID != disk.ID {
		t.Fatalf("member disks = %+v, err = %v", disks, err)
	}
	interfaces, err := st.ListInterfacesByGroupMemberID(ctx, member.ID)
	if err != nil || len(interfaces) != 1 || interfaces[0].ID != iface.ID {
		t.Fatalf("member interfaces = %+v, err = %v", interfaces, err)
	}
	if err := st.SetDiskGroupMember(ctx, 999, nil); !errors.Is(err, store.ErrDiskNotFound) {
		t.Fatalf("missing disk group member error = %v", err)
	}
	if err := st.SetInterfaceGroupMember(ctx, 999, nil); !errors.Is(err, store.ErrInterfaceNotFound) {
		t.Fatalf("missing interface group member error = %v", err)
	}
	if err := st.SetDiskGroupMember(ctx, disk.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetInterfaceGroupMember(ctx, iface.ID, nil); err != nil {
		t.Fatal(err)
	}

	if count, err := st.CountTrackedGroupMembers(ctx, group.ID); err != nil || count != 1 {
		t.Fatalf("tracked members = %d, err = %v", count, err)
	}
	if _, err := st.GetLightVMGroupCounts(ctx, 999); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("missing group counts error = %v", err)
	}
	counts, err := st.ListLightVMGroupCounts(ctx)
	if err != nil || len(counts) != 2 {
		t.Fatalf("group counts = %+v, err = %v", counts, err)
	}

	if _, err := st.GetLightVMGroup(ctx, group.ID); err != nil {
		t.Fatalf("get group: %v", err)
	}
	if err := st.ClearLightVMGroupOwner(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ClearLightVMGroupOwner(ctx, "missing"); !errors.Is(err, store.ErrLightVMNotFound) {
		t.Fatalf("clear missing owner error = %v", err)
	}
	if deleted, _, err := st.SetLightVMGroupDeleting(ctx, 999, false); !errors.Is(err, store.ErrLightVMGroupNotFound) || deleted {
		t.Fatalf("delete missing group = %v deleted=%v", err, deleted)
	}
	if deleted, deleting, err := st.SetLightVMGroupDeleting(ctx, group.ID, false); err != nil || deleted || deleting.State != "deleting" {
		t.Fatalf("mark non-empty deleting = %+v deleted=%v err=%v", deleting, deleted, err)
	}
	if err := st.DeleteLightVMGroup(ctx, group.ID); !errors.Is(err, store.ErrLightVMGroupNotEmpty) {
		t.Fatalf("delete non-empty group error = %v", err)
	}
	if _, created, err := st.CreateGroupMemberIntent(ctx, group.ID, "deleting-member", version3.ID, version3.Version, "running"); err != nil || created {
		t.Fatalf("deleting group intent created=%v err=%v", created, err)
	}
	if _, err := st.GetLightVMByGroupMemberID(ctx, 999); !errors.Is(err, store.ErrLightVMNotFound) {
		t.Fatalf("missing member lightvm error = %v", err)
	}
	if err := st.DeleteGroupMember(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteGroupMember(ctx, member.ID); !errors.Is(err, store.ErrLightVMGroupMemberNotFound) {
		t.Fatalf("double member delete error = %v", err)
	}
	if err := st.DeleteLightVMGroup(ctx, beta.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLightVMGroup(ctx, beta.ID); !errors.Is(err, store.ErrLightVMGroupNotFound) {
		t.Fatalf("double group delete error = %v", err)
	}
	if template2.ID == 0 || template.ID == 0 {
		t.Fatal("templates missing")
	}
}

func boolPtr(value bool) *bool       { return &value }
func uint32Ptr(value uint32) *uint32 { return &value }
