package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	rookeryv1 "github.com/voidstarit/rookery/design/gen/rookery/v1"
	"github.com/voidstarit/rookery/internal/store"
)

const coverageTemplateImage = "example.test/rootfs@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type coverageWaker struct{ calls int }

func (w *coverageWaker) WakeFleet() { w.calls++ }

func openCoverageGatewayStore(t *testing.T) (*store.Store, store.LightVMKernel, store.LightVMInitramfs) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "gateway-coverage.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	kernel, err := st.CreateLightVMKernel(ctx, store.LightVMKernel{
		Name: "coverage-vmlinuz", Path: "/tmp/vmlinuz", FileName: "vmlinuz", SizeBytes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	initramfs, err := st.CreateLightVMInitramfs(ctx, store.LightVMInitramfs{
		Name: "coverage-initramfs", Path: "/tmp/initramfs", FileName: "initramfs", SizeBytes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return st, kernel, initramfs
}

func coverageProtoSpec(kernelID, initramfsID int64) *rookeryv1.LightVMTemplateSpec {
	readOnly := true
	throttle := int64(3)
	envValue := "prod"
	return &rookeryv1.LightVMTemplateSpec{
		Vcpus: 2, MemoryMb: 1024, CgroupClass: "default",
		KernelId: kernelID, InitramfsId: initramfsID, Image: coverageTemplateImage,
		Env:            []*rookeryv1.LightVMEnvVar{{Name: "APP_ENV", Value: envValue}},
		ExecutablePath: "/bin/app", ExecutableArgs: []string{"--listen"},
		ExecutableScript: "#!/bin/sh\n", Append: "console=hvc0", ConsoleEnabled: true,
		Consoles: []*rookeryv1.LightVMConsole{{Name: "console"}},
		VirtiofsShares: []*rookeryv1.LightVMVirtioFSShare{
			{HostPath: "/tmp/share", Tag: "share", ReadOnly: &readOnly},
		},
		Disks: []*rookeryv1.TemplateDiskEntry{
			{StorageBackendId: 1, SizeGb: 10, ThrottleClassId: &throttle, Serial: "data"},
		},
		Interfaces: []*rookeryv1.TemplateInterfaceEntry{
			{NetworkId: 1, IngressAclIds: []int64{1}, EgressAclIds: []int64{2}},
		},
	}
}

func TestLightVMTemplateServiceCoverage(t *testing.T) {
	ctx := context.Background()
	st, kernel, initramfs := openCoverageGatewayStore(t)
	svc := &lightVMTemplateService{store: st}

	list, err := svc.ListLightVMTemplates(ctx, &rookeryv1.ListLightVMTemplatesRequest{})
	if err != nil || len(list.GetTemplates()) != 0 {
		t.Fatalf("empty templates = %+v, err = %v", list, err)
	}

	invalid := []struct {
		name string
		spec *rookeryv1.LightVMTemplateSpec
	}{
		{name: "nil spec", spec: nil},
		{name: "bad vcpus", spec: &rookeryv1.LightVMTemplateSpec{Vcpus: 0, MemoryMb: 1024, KernelId: kernel.ID, InitramfsId: initramfs.ID, Image: coverageTemplateImage}},
		{name: "bad memory", spec: &rookeryv1.LightVMTemplateSpec{Vcpus: 1, MemoryMb: 1, KernelId: kernel.ID, InitramfsId: initramfs.ID, Image: coverageTemplateImage}},
		{name: "bad image", spec: &rookeryv1.LightVMTemplateSpec{Vcpus: 1, MemoryMb: 512, KernelId: kernel.ID, InitramfsId: initramfs.ID, Image: "alpine"}},
		{name: "missing kernel", spec: &rookeryv1.LightVMTemplateSpec{Vcpus: 1, MemoryMb: 512, KernelId: 999, InitramfsId: initramfs.ID, Image: coverageTemplateImage}},
		{name: "missing initramfs", spec: &rookeryv1.LightVMTemplateSpec{Vcpus: 1, MemoryMb: 512, KernelId: kernel.ID, InitramfsId: 999, Image: coverageTemplateImage}},
		{name: "bad disk", spec: func() *rookeryv1.LightVMTemplateSpec {
			spec := coverageProtoSpec(kernel.ID, initramfs.ID)
			spec.Disks = []*rookeryv1.TemplateDiskEntry{{StorageBackendId: 0, SizeGb: 0}}
			return spec
		}()},
		{name: "bad interface", spec: func() *rookeryv1.LightVMTemplateSpec {
			spec := coverageProtoSpec(kernel.ID, initramfs.ID)
			spec.Interfaces = []*rookeryv1.TemplateInterfaceEntry{{NetworkId: 0}}
			return spec
		}()},
		{name: "writable share", spec: func() *rookeryv1.LightVMTemplateSpec {
			spec := coverageProtoSpec(kernel.ID, initramfs.ID)
			writable := false
			spec.VirtiofsShares = []*rookeryv1.LightVMVirtioFSShare{{HostPath: "/tmp/share", Tag: "share", ReadOnly: &writable}}
			return spec
		}()},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			_, err := svc.CreateLightVMTemplate(ctx, &rookeryv1.CreateLightVMTemplateRequest{
				Name: "invalid", Spec: test.spec,
			})
			if status.Code(err) != codes.InvalidArgument {
				t.Fatalf("error = %v, want InvalidArgument", err)
			}
		})
	}

	created, err := svc.CreateLightVMTemplate(ctx, &rookeryv1.CreateLightVMTemplateRequest{
		Name: "web", Description: "web fleet", Spec: coverageProtoSpec(kernel.ID, initramfs.ID),
	})
	if err != nil {
		t.Fatalf("create template: %v", err)
	}
	if created.GetId() == 0 || created.GetLatestVersion() != 1 || created.GetVersionCount() != 1 {
		t.Fatalf("created template = %+v", created)
	}
	if _, err := svc.CreateLightVMTemplate(ctx, &rookeryv1.CreateLightVMTemplateRequest{
		Name: "web", Spec: coverageProtoSpec(kernel.ID, initramfs.ID),
	}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate template error = %v", err)
	}
	got, err := svc.GetLightVMTemplate(ctx, &rookeryv1.GetLightVMTemplateRequest{Id: created.GetId()})
	if err != nil || got.GetName() != "web" {
		t.Fatalf("get template = %+v, err = %v", got, err)
	}
	if _, err := svc.GetLightVMTemplate(ctx, &rookeryv1.GetLightVMTemplateRequest{Id: 999}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing template error = %v", err)
	}
	version, err := svc.GetLightVMTemplateVersion(ctx, &rookeryv1.GetLightVMTemplateVersionRequest{
		Id: created.GetId(), VersionId: created.GetLatestVersionId(),
	})
	if err != nil || version.GetSpec().GetDisks()[0].GetThrottleClassId() != 3 || version.GetSpec().GetInterfaces()[0].GetNetworkId() != 1 ||
		version.GetSpec().GetVirtiofsShares()[0].GetReadOnly() != true || len(version.GetSpec().GetEnv()) != 1 {
		t.Fatalf("template version = %+v, err = %v", version, err)
	}
	versions, err := svc.ListLightVMTemplateVersions(ctx, &rookeryv1.ListLightVMTemplateVersionsRequest{Id: created.GetId()})
	if err != nil || len(versions.GetVersions()) != 1 {
		t.Fatalf("versions = %+v, err = %v", versions, err)
	}
	if _, err := svc.ListLightVMTemplateVersions(ctx, &rookeryv1.ListLightVMTemplateVersionsRequest{Id: 999}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing versions error = %v", err)
	}

	name := "web-renamed"
	updated, err := svc.UpdateLightVMTemplate(ctx, &rookeryv1.UpdateLightVMTemplateRequest{
		Id: created.GetId(), Name: &name,
	})
	if err != nil || updated.GetName() != "web-renamed" || updated.GetDescription() != "web fleet" {
		t.Fatalf("updated template = %+v, err = %v", updated, err)
	}
	description := "changed"
	updated, err = svc.UpdateLightVMTemplate(ctx, &rookeryv1.UpdateLightVMTemplateRequest{
		Id: created.GetId(), Description: &description,
	})
	if err != nil || updated.GetDescription() != "changed" {
		t.Fatalf("description update = %+v, err = %v", updated, err)
	}
	if _, err := svc.UpdateLightVMTemplate(ctx, &rookeryv1.UpdateLightVMTemplateRequest{Id: 999}); status.Code(err) != codes.NotFound {
		t.Fatalf("update missing template error = %v", err)
	}

	nextSpec := coverageProtoSpec(kernel.ID, initramfs.ID)
	nextSpec.Vcpus = 4
	version2, err := svc.CreateLightVMTemplateVersion(ctx, &rookeryv1.CreateLightVMTemplateVersionRequest{
		Id: created.GetId(), Spec: nextSpec,
	})
	if err != nil || version2.GetVersion() != 2 {
		t.Fatalf("version2 = %+v, err = %v", version2, err)
	}
	if _, err := svc.CreateLightVMTemplateVersion(ctx, &rookeryv1.CreateLightVMTemplateVersionRequest{
		Id: 999, Spec: nextSpec,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("version for missing template error = %v", err)
	}
	if _, err := svc.GetLightVMTemplateVersion(ctx, &rookeryv1.GetLightVMTemplateVersionRequest{
		Id: created.GetId(), VersionId: 999,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing version error = %v", err)
	}

	group, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "pinned", TemplateVersionID: version2.GetId(), DesiredCount: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteLightVMTemplate(ctx, &rookeryv1.DeleteLightVMTemplateRequest{Id: created.GetId()}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("delete pinned template error = %v", err)
	}
	if err := st.DeleteLightVMGroup(ctx, group.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.DeleteLightVMTemplate(ctx, &rookeryv1.DeleteLightVMTemplateRequest{Id: created.GetId()}); err != nil {
		t.Fatalf("delete template: %v", err)
	}
	if _, err := svc.DeleteLightVMTemplate(ctx, &rookeryv1.DeleteLightVMTemplateRequest{Id: created.GetId()}); status.Code(err) != codes.NotFound {
		t.Fatalf("delete missing template error = %v", err)
	}

	if lightVMTemplateError(errors.New("boom")) == nil || status.Code(lightVMTemplateError(store.ErrLightVMTemplateNameTaken)) != codes.AlreadyExists {
		t.Fatal("template error mapping failed")
	}
}

func TestLightVMGroupServiceCoverage(t *testing.T) {
	ctx := context.Background()
	st, kernel, initramfs := openCoverageGatewayStore(t)
	templateSvc := &lightVMTemplateService{store: st}
	template, err := templateSvc.CreateLightVMTemplate(ctx, &rookeryv1.CreateLightVMTemplateRequest{
		Name: "web", Spec: coverageProtoSpec(kernel.ID, initramfs.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	versionID := template.GetLatestVersionId()
	waker := &coverageWaker{}
	svc := &lightVMGroupService{store: st, waker: waker}

	if list, err := svc.ListLightVMGroups(ctx, &rookeryv1.ListLightVMGroupsRequest{}); err != nil || len(list.GetGroups()) != 0 {
		t.Fatalf("empty groups = %+v, err = %v", list, err)
	}
	paused := true
	group, err := svc.CreateLightVMGroup(ctx, &rookeryv1.CreateLightVMGroupRequest{
		Name: "web-group", Description: "fleet", TemplateVersionId: versionID, DesiredCount: 2, Paused: &paused,
	})
	if err != nil || group.GetName() != "web-group" || !group.GetPaused() || waker.calls != 1 {
		t.Fatalf("created group = %+v, calls = %d, err = %v", group, waker.calls, err)
	}
	if _, err := svc.CreateLightVMGroup(ctx, &rookeryv1.CreateLightVMGroupRequest{
		Name: "web-group", TemplateVersionId: versionID,
	}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate group error = %v", err)
	}
	if _, err := svc.CreateLightVMGroup(ctx, &rookeryv1.CreateLightVMGroupRequest{
		Name: "missing-version", TemplateVersionId: 999,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing template version group error = %v", err)
	}
	if _, err := svc.GetLightVMGroup(ctx, &rookeryv1.GetLightVMGroupRequest{Id: 999}); status.Code(err) != codes.NotFound {
		t.Fatalf("missing group error = %v", err)
	}
	got, err := svc.GetLightVMGroup(ctx, &rookeryv1.GetLightVMGroupRequest{Id: group.GetId()})
	if err != nil || got.GetGroup().GetName() != "web-group" {
		t.Fatalf("get group = %+v, err = %v", got, err)
	}

	name := "web-group-2"
	description := "updated"
	desired := uint32(1)
	unpaused := false
	updated, err := svc.UpdateLightVMGroup(ctx, &rookeryv1.UpdateLightVMGroupRequest{
		Id: group.GetId(), Name: &name, Description: &description, TemplateVersionId: &versionID,
		DesiredCount: &desired, Paused: &unpaused,
	})
	if err != nil || updated.GetName() != "web-group-2" || updated.GetDesiredCount() != 1 || updated.GetPaused() {
		t.Fatalf("updated group = %+v, err = %v", updated, err)
	}
	if _, err := svc.UpdateLightVMGroup(ctx, &rookeryv1.UpdateLightVMGroupRequest{Id: 999}); status.Code(err) != codes.NotFound {
		t.Fatalf("update missing group error = %v", err)
	}

	member, created, err := st.CreateGroupMemberIntent(ctx, group.GetId(), "member-a", versionID, 1, "stopped")
	if err != nil || !created {
		t.Fatalf("member intent = %+v, created=%v, err=%v", member, created, err)
	}
	started, err := svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: member.ID,
	})
	if err != nil || started.GetDesiredState() != store.DesiredRunning {
		t.Fatalf("start member = %+v, err = %v", started, err)
	}
	stopped, err := svc.StopLightVMGroupMember(ctx, &rookeryv1.StopLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: member.ID,
	})
	if err != nil || stopped.GetDesiredState() != store.DesiredStopped {
		t.Fatalf("stop member = %+v, err = %v", stopped, err)
	}
	if _, err := svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: 999, MemberId: member.ID,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("start missing group error = %v", err)
	}
	if _, err := svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: 999,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("start missing member error = %v", err)
	}
	other, err := st.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "other-group", TemplateVersionID: versionID, DesiredCount: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: other.ID, MemberId: member.ID,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("cross-group member error = %v", err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.GetId(), store.LightVMGroupUpdate{Paused: boolPointer(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: member.ID,
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("paused group start error = %v", err)
	}
	if _, err := st.UpdateLightVMGroup(ctx, group.GetId(), store.LightVMGroupUpdate{Paused: boolPointer(false)}); err != nil {
		t.Fatal(err)
	}

	vm, err := st.CreateLightVM(ctx, store.LightVM{
		Name: "member-vm", VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: coverageTemplateImage, GroupMemberID: &member.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	started, err = svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: member.ID,
	})
	if err != nil || started.GetWorkloadId() != vm.ID || started.GetDesiredState() != store.DesiredRunning {
		t.Fatalf("start member with vm = %+v, err = %v", started, err)
	}
	if _, err := svc.StopLightVMGroupMember(ctx, &rookeryv1.StopLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: member.ID,
	}); err != nil {
		t.Fatalf("stop member with vm: %v", err)
	}
	if err := st.UpdateGroupReconcile(ctx, group.GetId(), time.Now(), "last error", 1, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberRetry(ctx, member.ID, 1, time.Now().Add(time.Minute), "retry"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGroupMemberState(ctx, member.ID, "removing"); err != nil {
		t.Fatal(err)
	}
	got, err = svc.GetLightVMGroup(ctx, &rookeryv1.GetLightVMGroupRequest{Id: group.GetId()})
	if err != nil || got.GetGroup().GetLastReconcileAt() == nil || len(got.GetGroup().GetMembers()) != 1 ||
		got.GetGroup().GetMembers()[0].GetNextRetryAt() == nil || got.GetGroup().GetMembers()[0].GetWorkloadId() != vm.ID {
		t.Fatalf("group with member = %+v, err = %v", got, err)
	}

	deleteResp, err := svc.DeleteLightVMGroup(ctx, &rookeryv1.DeleteLightVMGroupRequest{Id: group.GetId()})
	if err != nil || deleteResp.GetState() != "deleting" {
		t.Fatalf("delete non-empty group = %+v, err = %v", deleteResp, err)
	}
	if _, err := svc.StartLightVMGroupMember(ctx, &rookeryv1.StartLightVMGroupMemberRequest{
		Id: group.GetId(), MemberId: member.ID,
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("deleting group start error = %v", err)
	}
	if err := st.ClearLightVMGroupOwner(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLightVM(ctx, vm.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteGroupMember(ctx, member.ID); err != nil {
		t.Fatal(err)
	}
	deleteResp, err = svc.DeleteLightVMGroup(ctx, &rookeryv1.DeleteLightVMGroupRequest{Id: group.GetId()})
	if err != nil || deleteResp.GetState() != "deleted" {
		t.Fatalf("delete empty group = %+v, err = %v", deleteResp, err)
	}
	if _, err := svc.DeleteLightVMGroup(ctx, &rookeryv1.DeleteLightVMGroupRequest{Id: group.GetId()}); status.Code(err) != codes.NotFound {
		t.Fatalf("delete missing group error = %v", err)
	}
	if err := st.DeleteLightVMGroup(ctx, other.ID); err != nil {
		t.Fatal(err)
	}

	if lightVMGroupError(errors.New("boom")) == nil || status.Code(lightVMGroupError(store.ErrLightVMGroupNameTaken)) != codes.AlreadyExists {
		t.Fatal("group error mapping failed")
	}
	nilWaker := &lightVMGroupService{store: st}
	nilWaker.wake()
}

func boolPointer(value bool) *bool { return &value }

func TestLightVMTemplateGroupServiceErrorCoverage(t *testing.T) {
	ctx := context.Background()
	st, kernel, initramfs := openCoverageGatewayStore(t)
	svc := &lightVMTemplateService{store: st}
	first, err := svc.CreateLightVMTemplate(ctx, &rookeryv1.CreateLightVMTemplateRequest{
		Name: "first", Spec: coverageProtoSpec(kernel.ID, initramfs.ID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateLightVMTemplate(ctx, &rookeryv1.CreateLightVMTemplateRequest{
		Name: "second", Spec: coverageProtoSpec(kernel.ID, initramfs.ID),
	}); err != nil {
		t.Fatal(err)
	}
	duplicateName := "second"
	if _, err := svc.UpdateLightVMTemplate(ctx, &rookeryv1.UpdateLightVMTemplateRequest{
		Id: first.GetId(), Name: &duplicateName,
	}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate template update error = %v", err)
	}
	if _, err := svc.CreateLightVMTemplateVersion(ctx, &rookeryv1.CreateLightVMTemplateVersionRequest{
		Id: first.GetId(), Spec: nil,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("nil version spec error = %v", err)
	}
	missingKernel := coverageProtoSpec(999, initramfs.ID)
	if _, err := svc.CreateLightVMTemplateVersion(ctx, &rookeryv1.CreateLightVMTemplateVersionRequest{
		Id: first.GetId(), Spec: missingKernel,
	}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing kernel version error = %v", err)
	}
	if _, err := svc.GetLightVMTemplateVersion(ctx, &rookeryv1.GetLightVMTemplateVersionRequest{
		Id: first.GetId() + 99, VersionId: first.GetLatestVersionId(),
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("wrong-parent version error = %v", err)
	}

	waker := &coverageWaker{}
	groupSvc := &lightVMGroupService{store: st, waker: waker}
	group, err := groupSvc.CreateLightVMGroup(ctx, &rookeryv1.CreateLightVMGroupRequest{
		Name: "list-group", TemplateVersionId: first.GetLatestVersionId(),
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := groupSvc.ListLightVMGroups(ctx, &rookeryv1.ListLightVMGroupsRequest{})
	if err != nil || len(list.GetGroups()) != 1 {
		t.Fatalf("group list = %+v, err = %v", list, err)
	}
	if _, err := groupSvc.UpdateLightVMGroup(ctx, &rookeryv1.UpdateLightVMGroupRequest{
		Id: group.GetId(), Name: ptrString("list-group"),
	}); err != nil {
		t.Fatalf("group update no-change: %v", err)
	}
	if waker.calls < 2 {
		t.Fatalf("waker calls = %d, want >= 2", waker.calls)
	}

	closed, err := store.Open(filepath.Join(t.TempDir(), "closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	closedTemplates := &lightVMTemplateService{store: closed}
	if _, err := closedTemplates.ListLightVMTemplates(ctx, &rookeryv1.ListLightVMTemplatesRequest{}); status.Code(err) != codes.Internal {
		t.Fatalf("closed template list error = %v", err)
	}
	closedGroups := &lightVMGroupService{store: closed}
	if _, err := closedGroups.ListLightVMGroups(ctx, &rookeryv1.ListLightVMGroupsRequest{}); status.Code(err) != codes.Internal {
		t.Fatalf("closed group list error = %v", err)
	}
}

func ptrString(value string) *string { return &value }
