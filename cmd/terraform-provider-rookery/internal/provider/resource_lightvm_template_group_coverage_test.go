package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/voidstarit/rookery/internal/store"
)

const coverageProviderImage = "example.test/rootfs@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func coverageTemplateSpecModel(ctx context.Context, t *testing.T, kernelID, initramfsID int64) lightVMTemplateSpecModel {
	t.Helper()
	envType := types.ObjectType{AttrTypes: map[string]attr.Type{"name": types.StringType, "value": types.StringType}}
	diskType := types.ObjectType{AttrTypes: map[string]attr.Type{
		"storage_backend_id": types.Int64Type, "size_gb": types.Int64Type,
		"throttle_class_id": types.Int64Type, "serial": types.StringType,
	}}
	ifaceType := types.ObjectType{AttrTypes: map[string]attr.Type{
		"network_id":      types.Int64Type,
		"ingress_acl_ids": types.ListType{ElemType: types.Int64Type},
		"egress_acl_ids":  types.ListType{ElemType: types.Int64Type},
	}}
	return lightVMTemplateSpecModel{
		VCPUs: types.Int64Value(2), MemoryMB: types.Int64Value(1024),
		CgroupClass: types.StringValue("default"), KernelID: types.Int64Value(kernelID),
		InitramfsID: types.Int64Value(initramfsID), Image: types.StringValue(coverageProviderImage),
		Env: testList(t, ctx, envType, []lightVMEnvModel{{
			Name: types.StringValue("APP_ENV"), Value: types.StringValue("prod"),
		}}),
		ExecutablePath: types.StringValue("/bin/app"),
		ExecutableArgs: testList(t, ctx, types.StringType, []string{"--listen"}),
		Append:         types.StringValue(""),
		ConsoleEnabled: types.BoolValue(true),
		Disks: testList(t, ctx, diskType, []lightVMTemplateDiskModel{{
			StorageBackendID: types.Int64Value(1), SizeGB: types.Int64Value(10),
			ThrottleClassID: types.Int64Value(2), Serial: types.StringValue("data"),
		}, {
			StorageBackendID: types.Int64Value(1), SizeGB: types.Int64Value(5),
			ThrottleClassID: types.Int64Null(), Serial: types.StringNull(),
		}}),
		Interfaces: testList(t, ctx, ifaceType, []lightVMTemplateInterfaceModel{{
			NetworkID:     types.Int64Value(1),
			IngressACLIDs: testList(t, ctx, types.Int64Type, []int64{1}),
			EgressACLIDs:  testList(t, ctx, types.Int64Type, []int64{2}),
		}}),
	}
}

func TestLightVMTemplateResourceCoverage(t *testing.T) {
	ctx := context.Background()
	api := newProviderTestAPI(t)
	kernel, err := api.store.CreateLightVMKernel(ctx, store.LightVMKernel{Name: "vmlinuz", Path: "/tmp/vmlinuz", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	initramfs, err := api.store.CreateLightVMInitramfs(ctx, store.LightVMInitramfs{Name: "initramfs", Path: "/tmp/initramfs", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}

	meta := resource.MetadataResponse{}
	(&lightVMTemplateResource{}).Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "rookery"}, &meta)
	if meta.TypeName != "rookery_lightvm_template" {
		t.Fatalf("template type name = %q", meta.TypeName)
	}

	missingClient := &lightVMTemplateResource{}
	schema := artifactSchema(t, missingClient)
	model := lightVMTemplateModel{
		ID: types.Int64Null(), Name: types.StringValue("no-client"),
		Description:      types.StringValue(""),
		CurrentVersionID: types.Int64Null(), LatestVersionID: types.Int64Null(),
		LatestVersion: types.Int64Null(), VersionCount: types.Int64Null(),
		Spec: coverageTemplateSpecModel(ctx, t, kernel.ID, initramfs.ID),
	}
	var createResp resource.CreateResponse
	createResp.State = tfsdk.State{Schema: schema}
	missingClient.Create(ctx, resource.CreateRequest{Plan: planForModel(t, schema, &model)}, &createResp)
	if !createResp.Diagnostics.HasError() {
		t.Fatal("template create without client succeeded")
	}
	readResp := resource.ReadResponse{State: stateForModel(t, schema, &model)}
	missingClient.Read(ctx, resource.ReadRequest{State: readResp.State}, &readResp)
	if !readResp.Diagnostics.HasError() {
		t.Fatal("template read without client succeeded")
	}
	updateResp := resource.UpdateResponse{State: stateForModel(t, schema, &model)}
	missingClient.Update(ctx, resource.UpdateRequest{Plan: planForModel(t, schema, &model), State: updateResp.State}, &updateResp)
	if !updateResp.Diagnostics.HasError() {
		t.Fatal("template update without client succeeded")
	}
	deleteResp := resource.DeleteResponse{State: stateForModel(t, schema, &model)}
	missingClient.Delete(ctx, resource.DeleteRequest{State: deleteResp.State}, &deleteResp)
	if !deleteResp.Diagnostics.HasError() {
		t.Fatal("template delete without client succeeded")
	}

	value := &lightVMTemplateResource{}
	value.client = api.client
	valueSchema := artifactSchema(t, value)

	invalid := planForModel(t, valueSchema, &lightVMTemplateModel{
		ID: types.Int64Null(), Name: types.StringValue("invalid"),
		Description:      types.StringValue(""),
		CurrentVersionID: types.Int64Null(), LatestVersionID: types.Int64Null(),
		LatestVersion: types.Int64Null(), VersionCount: types.Int64Null(),
		Spec: func() lightVMTemplateSpecModel {
			spec := coverageTemplateSpecModel(ctx, t, 999, initramfs.ID)
			spec.Image = types.StringValue("not-a-digest")
			return spec
		}(),
	})
	invalidResp := resource.CreateResponse{State: tfsdk.State{Schema: valueSchema}}
	value.Create(ctx, resource.CreateRequest{Plan: invalid}, &invalidResp)
	if !invalidResp.Diagnostics.HasError() {
		t.Fatal("invalid template spec was accepted")
	}

	planModel := lightVMTemplateModel{
		ID: types.Int64Null(), Name: types.StringValue("coverage"), Description: types.StringValue("desc"),
		CurrentVersionID: types.Int64Null(), LatestVersionID: types.Int64Null(),
		LatestVersion: types.Int64Null(), VersionCount: types.Int64Null(),
		Spec: coverageTemplateSpecModel(ctx, t, kernel.ID, initramfs.ID),
	}
	createdResp := resource.CreateResponse{State: tfsdk.State{Schema: valueSchema}}
	value.Create(ctx, resource.CreateRequest{Plan: planForModel(t, valueSchema, &planModel)}, &createdResp)
	if createdResp.Diagnostics.HasError() {
		t.Fatalf("create template: %v", createdResp.Diagnostics)
	}
	var created lightVMTemplateModel
	if diags := createdResp.State.Get(ctx, &created); diags.HasError() {
		t.Fatal(diags)
	}
	if created.ID.ValueInt64() == 0 || created.CurrentVersionID.ValueInt64() == 0 ||
		created.Spec.Append.ValueString() == "" || created.Spec.Env.IsNull() ||
		created.Spec.Disks.IsNull() || created.Spec.Interfaces.IsNull() {
		t.Fatalf("created template = %+v", created)
	}

	readSuccess := resource.ReadResponse{State: stateForModel(t, valueSchema, &created)}
	value.Read(ctx, resource.ReadRequest{State: readSuccess.State}, &readSuccess)
	if readSuccess.Diagnostics.HasError() {
		t.Fatalf("read template: %v", readSuccess.Diagnostics)
	}
	notFoundState := created
	notFoundState.ID = types.Int64Value(999)
	readMissing := resource.ReadResponse{State: stateForModel(t, valueSchema, &notFoundState)}
	value.Read(ctx, resource.ReadRequest{State: readMissing.State}, &readMissing)
	if readMissing.Diagnostics.HasError() {
		t.Fatalf("read missing template error: %v", readMissing.Diagnostics)
	}
	badVersion := created
	badVersion.CurrentVersionID = types.Int64Value(999)
	readBadVersion := resource.ReadResponse{State: stateForModel(t, valueSchema, &badVersion)}
	value.Read(ctx, resource.ReadRequest{State: readBadVersion.State}, &readBadVersion)
	if !readBadVersion.Diagnostics.HasError() {
		t.Fatal("read template with missing current version succeeded")
	}

	updateMetadata := created
	updateMetadata.Description = types.StringValue("changed")
	metadataResp := resource.UpdateResponse{State: stateForModel(t, valueSchema, &created)}
	value.Update(ctx, resource.UpdateRequest{
		Plan: planForModel(t, valueSchema, &updateMetadata), State: metadataResp.State,
	}, &metadataResp)
	if metadataResp.Diagnostics.HasError() {
		t.Fatalf("update metadata: %v", metadataResp.Diagnostics)
	}
	var updatedMetadata lightVMTemplateModel
	_ = metadataResp.State.Get(ctx, &updatedMetadata)
	if updatedMetadata.CurrentVersionID != created.CurrentVersionID || updatedMetadata.Description.ValueString() != "changed" {
		t.Fatalf("metadata update = %+v", updatedMetadata)
	}

	updateSpec := updatedMetadata
	updateSpec.Spec.VCPUs = types.Int64Value(4)
	updateSpec.CurrentVersionID = types.Int64Null()
	updateSpecResp := resource.UpdateResponse{State: stateForModel(t, valueSchema, &updatedMetadata)}
	value.Update(ctx, resource.UpdateRequest{
		Plan: planForModel(t, valueSchema, &updateSpec), State: updateSpecResp.State,
	}, &updateSpecResp)
	if updateSpecResp.Diagnostics.HasError() {
		t.Fatalf("update spec: %v", updateSpecResp.Diagnostics)
	}
	var updatedSpec lightVMTemplateModel
	_ = updateSpecResp.State.Get(ctx, &updatedSpec)
	if updatedSpec.CurrentVersionID == created.CurrentVersionID || updatedSpec.LatestVersion.ValueInt64() != 2 {
		t.Fatalf("spec update = %+v", updatedSpec)
	}
	badSpecUpdate := updatedSpec
	badSpecUpdate.ID = types.Int64Value(999)
	badSpecResp := resource.UpdateResponse{State: stateForModel(t, valueSchema, &updatedSpec)}
	value.Update(ctx, resource.UpdateRequest{
		Plan: planForModel(t, valueSchema, &badSpecUpdate), State: badSpecResp.State,
	}, &badSpecResp)
	if !badSpecResp.Diagnostics.HasError() {
		t.Fatal("update missing template succeeded")
	}

	deleteOk := resource.DeleteResponse{State: stateForModel(t, valueSchema, &updatedSpec)}
	value.Delete(ctx, resource.DeleteRequest{State: deleteOk.State}, &deleteOk)
	if deleteOk.Diagnostics.HasError() {
		t.Fatalf("delete template: %v", deleteOk.Diagnostics)
	}
	deleteMissing := resource.DeleteResponse{State: stateForModel(t, valueSchema, &updatedSpec)}
	value.Delete(ctx, resource.DeleteRequest{State: deleteMissing.State}, &deleteMissing)
	if deleteMissing.Diagnostics.HasError() {
		t.Fatalf("delete missing template: %v", deleteMissing.Diagnostics)
	}

	importResp := resource.ImportStateResponse{State: stateForModel(t, valueSchema, &planModel)}
	value.ImportState(ctx, resource.ImportStateRequest{ID: "42"}, &importResp)
	if importResp.Diagnostics.HasError() {
		t.Fatalf("import template: %v", importResp.Diagnostics)
	}
	importBad := resource.ImportStateResponse{State: stateForModel(t, valueSchema, &planModel)}
	value.ImportState(ctx, resource.ImportStateRequest{ID: "bad"}, &importBad)
	if !importBad.Diagnostics.HasError() {
		t.Fatal("invalid template import succeeded")
	}
}

func TestLightVMGroupResourceCoverage(t *testing.T) {
	ctx := context.Background()
	api := newProviderTestAPI(t)
	kernel, err := api.store.CreateLightVMKernel(ctx, store.LightVMKernel{Name: "vmlinuz", Path: "/tmp/vmlinuz", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	initramfs, err := api.store.CreateLightVMInitramfs(ctx, store.LightVMInitramfs{Name: "initramfs", Path: "/tmp/initramfs", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	template, version, err := api.store.CreateLightVMTemplate(ctx, "template", "", store.LightVMTemplateSpec{
		VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: coverageProviderImage,
	})
	if err != nil {
		t.Fatal(err)
	}

	meta := resource.MetadataResponse{}
	(&lightVMGroupResource{}).Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "rookery"}, &meta)
	if meta.TypeName != "rookery_lightvm_group" {
		t.Fatalf("group type name = %q", meta.TypeName)
	}

	missingClient := &lightVMGroupResource{}
	schema := artifactSchema(t, missingClient)
	model := lightVMGroupModel{
		ID: types.Int64Null(), Name: types.StringValue("no-client"),
		Description: types.StringValue(""), TemplateVersionID: types.Int64Value(version.ID),
		DesiredCount: types.Int64Value(0), Paused: types.BoolNull(),
		WaitForReady: types.BoolValue(false), Timeout: types.StringNull(),
		ForceDestroy: types.BoolValue(false), DestroyTimeout: types.StringNull(),
	}
	var createResp resource.CreateResponse
	createResp.State = tfsdk.State{Schema: schema}
	missingClient.Create(ctx, resource.CreateRequest{Plan: planForModel(t, schema, &model)}, &createResp)
	if !createResp.Diagnostics.HasError() {
		t.Fatal("group create without client succeeded")
	}
	readResp := resource.ReadResponse{State: stateForModel(t, schema, &model)}
	missingClient.Read(ctx, resource.ReadRequest{State: readResp.State}, &readResp)
	if !readResp.Diagnostics.HasError() {
		t.Fatal("group read without client succeeded")
	}
	updateResp := resource.UpdateResponse{State: stateForModel(t, schema, &model)}
	missingClient.Update(ctx, resource.UpdateRequest{Plan: planForModel(t, schema, &model), State: updateResp.State}, &updateResp)
	if !updateResp.Diagnostics.HasError() {
		t.Fatal("group update without client succeeded")
	}
	deleteResp := resource.DeleteResponse{State: stateForModel(t, schema, &model)}
	missingClient.Delete(ctx, resource.DeleteRequest{State: deleteResp.State}, &deleteResp)
	if !deleteResp.Diagnostics.HasError() {
		t.Fatal("group delete without client succeeded")
	}

	value := &lightVMGroupResource{}
	value.client = api.client
	valueSchema := artifactSchema(t, value)
	paused := types.BoolValue(false)
	plan := lightVMGroupModel{
		ID: types.Int64Null(), Name: types.StringValue("coverage-group"),
		Description: types.StringValue("desc"), TemplateVersionID: types.Int64Value(version.ID),
		DesiredCount: types.Int64Value(0), Paused: paused,
		WaitForReady: types.BoolValue(true), Timeout: types.StringValue("2s"),
		ForceDestroy: types.BoolValue(true), DestroyTimeout: types.StringValue("2s"),
	}
	createdResp := resource.CreateResponse{State: tfsdk.State{Schema: valueSchema}}
	value.Create(ctx, resource.CreateRequest{Plan: planForModel(t, valueSchema, &plan)}, &createdResp)
	if createdResp.Diagnostics.HasError() {
		t.Fatalf("create group: %v", createdResp.Diagnostics)
	}
	var group lightVMGroupModel
	if diags := createdResp.State.Get(ctx, &group); diags.HasError() {
		t.Fatal(diags)
	}
	if group.ID.ValueInt64() == 0 || group.Name.ValueString() != "coverage-group" || group.Converged.IsNull() {
		t.Fatalf("created group = %+v", group)
	}

	readSuccess := resource.ReadResponse{State: stateForModel(t, valueSchema, &group)}
	value.Read(ctx, resource.ReadRequest{State: readSuccess.State}, &readSuccess)
	if readSuccess.Diagnostics.HasError() {
		t.Fatalf("read group: %v", readSuccess.Diagnostics)
	}
	missing := group
	missing.ID = types.Int64Value(999)
	readMissing := resource.ReadResponse{State: stateForModel(t, valueSchema, &missing)}
	value.Read(ctx, resource.ReadRequest{State: readMissing.State}, &readMissing)
	if readMissing.Diagnostics.HasError() {
		t.Fatalf("read missing group error: %v", readMissing.Diagnostics)
	}

	updatedPlan := group
	updatedPlan.Name = types.StringValue("coverage-group-2")
	updatedPlan.Description = types.StringValue("updated")
	updatedPlan.DesiredCount = types.Int64Value(0)
	updatedPlan.Paused = types.BoolValue(true)
	updatedPlan.TemplateVersionID = types.Int64Value(version.ID)
	updatedPlan.WaitForReady = types.BoolValue(true)
	updatedPlan.Timeout = types.StringNull()
	updatedPlan.DestroyTimeout = types.StringNull()
	groupUpdateResp := resource.UpdateResponse{State: stateForModel(t, valueSchema, &group)}
	value.Update(ctx, resource.UpdateRequest{
		Plan: planForModel(t, valueSchema, &updatedPlan), State: groupUpdateResp.State,
	}, &groupUpdateResp)
	if groupUpdateResp.Diagnostics.HasError() {
		t.Fatalf("update group: %v", groupUpdateResp.Diagnostics)
	}
	var updated lightVMGroupModel
	_ = groupUpdateResp.State.Get(ctx, &updated)
	if updated.Name.ValueString() != "coverage-group-2" || updated.Timeout.ValueString() != "2h" ||
		updated.DestroyTimeout.ValueString() != "6h" {
		t.Fatalf("updated group = %+v", updated)
	}
	// Update with optional fields null.
	sparse := updated
	sparse.Name = types.StringNull()
	sparse.Description = types.StringNull()
	sparse.TemplateVersionID = types.Int64Null()
	sparse.DesiredCount = types.Int64Null()
	sparse.Paused = types.BoolNull()
	sparseResp := resource.UpdateResponse{State: stateForModel(t, valueSchema, &updated)}
	value.Update(ctx, resource.UpdateRequest{
		Plan: planForModel(t, valueSchema, &sparse), State: sparseResp.State,
	}, &sparseResp)
	if sparseResp.Diagnostics.HasError() {
		t.Fatalf("sparse update group: %v", sparseResp.Diagnostics)
	}
	missingUpdate := updated
	missingUpdate.ID = types.Int64Value(999)
	missingResp := resource.UpdateResponse{State: stateForModel(t, valueSchema, &updated)}
	value.Update(ctx, resource.UpdateRequest{
		Plan: planForModel(t, valueSchema, &missingUpdate), State: missingResp.State,
	}, &missingResp)
	if !missingResp.Diagnostics.HasError() {
		t.Fatal("update missing group succeeded")
	}

	deleteOk := resource.DeleteResponse{State: stateForModel(t, valueSchema, &updated)}
	value.Delete(ctx, resource.DeleteRequest{State: deleteOk.State}, &deleteOk)
	if deleteOk.Diagnostics.HasError() {
		t.Fatalf("delete group: %v", deleteOk.Diagnostics)
	}
	// Empty group was removed immediately, so a repeat delete treats not-found as success.
	deleteAgain := resource.DeleteResponse{State: stateForModel(t, valueSchema, &updated)}
	value.Delete(ctx, resource.DeleteRequest{State: deleteAgain.State}, &deleteAgain)
	if deleteAgain.Diagnostics.HasError() {
		t.Fatalf("delete missing group: %v", deleteAgain.Diagnostics)
	}

	importResp := resource.ImportStateResponse{State: stateForModel(t, valueSchema, &group)}
	value.ImportState(ctx, resource.ImportStateRequest{ID: "42"}, &importResp)
	if importResp.Diagnostics.HasError() {
		t.Fatalf("import group: %v", importResp.Diagnostics)
	}
	importBad := resource.ImportStateResponse{State: stateForModel(t, valueSchema, &group)}
	value.ImportState(ctx, resource.ImportStateRequest{ID: "bad"}, &importBad)
	if !importBad.Diagnostics.HasError() {
		t.Fatal("invalid group import succeeded")
	}

	// Wait helpers: immediate success, disappearance, timeout, and errors.
	if err := waitForLightVMGroup(ctx, api.client, 999, 0, time.Second); err == nil || !strings.Contains(err.Error(), "disappeared") {
		t.Fatalf("wait missing group error = %v", err)
	}
	slowGroup, err := api.store.CreateLightVMGroup(ctx, store.LightVMGroup{
		Name: "slow-group", TemplateVersionID: version.ID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := waitForLightVMGroup(ctx, api.client, slowGroup.ID, 1, 20*time.Millisecond); err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Fatalf("wait timeout error = %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := waitForLightVMGroupDeleted(waitCtx, api.client, slowGroup.ID); err == nil {
		t.Fatal("deleted wait should time out while group exists")
	}
	if err := waitForLightVMGroupDeleted(ctx, api.client, 999); err != nil {
		t.Fatalf("wait deleted missing group: %v", err)
	}
	if got := durationOr(types.StringNull(), time.Hour); got != time.Hour {
		t.Fatalf("durationOr null = %s", got)
	}
	if got := durationOr(types.StringValue("bad"), time.Hour); got != time.Hour {
		t.Fatalf("durationOr invalid = %s", got)
	}
	if got := durationOr(types.StringValue("-1s"), time.Hour); got != time.Hour {
		t.Fatalf("durationOr negative = %s", got)
	}
	if got := durationOr(types.StringValue("5m"), time.Hour); got != 5*time.Minute {
		t.Fatalf("durationOr valid = %s", got)
	}
	if template.ID == 0 {
		t.Fatal("template missing")
	}
}

func TestLightVMTemplateAndGroupResourceErrorBranches(t *testing.T) {
	ctx := context.Background()
	api := newProviderTestAPI(t)
	kernel, err := api.store.CreateLightVMKernel(ctx, store.LightVMKernel{Name: "vmlinuz", Path: "/tmp/vmlinuz", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	initramfs, err := api.store.CreateLightVMInitramfs(ctx, store.LightVMInitramfs{Name: "initramfs", Path: "/tmp/initramfs", SizeBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	template, version, err := api.store.CreateLightVMTemplate(ctx, "error-template", "", store.LightVMTemplateSpec{
		VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: coverageProviderImage,
	})
	if err != nil {
		t.Fatal(err)
	}

	templateResource := &lightVMTemplateResource{configuredResource: configuredResource{client: api.client}}
	templateSchema := artifactSchema(t, templateResource)
	templateModel := lightVMTemplateModel{
		ID: types.Int64Value(template.ID), Name: types.StringValue(template.Name),
		Description: types.StringValue(""), CurrentVersionID: types.Int64Value(version.ID),
		LatestVersionID: types.Int64Value(version.ID), LatestVersion: types.Int64Value(1),
		VersionCount: types.Int64Value(1), Spec: coverageTemplateSpecModel(ctx, t, kernel.ID, initramfs.ID),
	}
	// Malformed/unset framework payloads exercise the diagnostics early returns.
	unsetCreate := resource.CreateResponse{State: tfsdk.State{Schema: templateSchema}}
	templateResource.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: templateSchema}}, &unsetCreate)
	if !unsetCreate.Diagnostics.HasError() {
		t.Fatal("unset template create plan succeeded")
	}
	unsetRead := resource.ReadResponse{State: tfsdk.State{Schema: templateSchema}}
	templateResource.Read(ctx, resource.ReadRequest{State: tfsdk.State{Schema: templateSchema}}, &unsetRead)
	if !unsetRead.Diagnostics.HasError() {
		t.Fatal("unset template read state succeeded")
	}
	unsetUpdate := resource.UpdateResponse{State: tfsdk.State{Schema: templateSchema}}
	templateResource.Update(ctx, resource.UpdateRequest{
		Plan: tfsdk.Plan{Schema: templateSchema}, State: tfsdk.State{Schema: templateSchema},
	}, &unsetUpdate)
	if !unsetUpdate.Diagnostics.HasError() {
		t.Fatal("unset template update plan succeeded")
	}
	unsetDelete := resource.DeleteResponse{State: tfsdk.State{Schema: templateSchema}}
	templateResource.Delete(ctx, resource.DeleteRequest{State: tfsdk.State{Schema: templateSchema}}, &unsetDelete)
	if !unsetDelete.Diagnostics.HasError() {
		t.Fatal("unset template delete state succeeded")
	}
	// Duplicate names and canceled calls exercise RPC error branches.
	duplicate := planForModel(t, templateSchema, &templateModel)
	duplicateResp := resource.CreateResponse{State: tfsdk.State{Schema: templateSchema}}
	templateResource.Create(ctx, resource.CreateRequest{Plan: duplicate}, &duplicateResp)
	if !duplicateResp.Diagnostics.HasError() {
		t.Fatal("duplicate template create succeeded")
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	cancelCreate := resource.CreateResponse{State: tfsdk.State{Schema: templateSchema}}
	templateResource.Create(canceledCtx, resource.CreateRequest{Plan: planForModel(t, templateSchema, &templateModel)}, &cancelCreate)
	if !cancelCreate.Diagnostics.HasError() {
		t.Fatal("canceled template create succeeded")
	}
	cancelRead := resource.ReadResponse{State: stateForModel(t, templateSchema, &templateModel)}
	templateResource.Read(canceledCtx, resource.ReadRequest{State: cancelRead.State}, &cancelRead)
	if !cancelRead.Diagnostics.HasError() {
		t.Fatal("canceled template read succeeded")
	}
	cancelUpdate := resource.UpdateResponse{State: stateForModel(t, templateSchema, &templateModel)}
	templateResource.Update(canceledCtx, resource.UpdateRequest{
		Plan: planForModel(t, templateSchema, &templateModel), State: cancelUpdate.State,
	}, &cancelUpdate)
	if !cancelUpdate.Diagnostics.HasError() {
		t.Fatal("canceled template update succeeded")
	}
	cancelDelete := resource.DeleteResponse{State: stateForModel(t, templateSchema, &templateModel)}
	templateResource.Delete(canceledCtx, resource.DeleteRequest{State: cancelDelete.State}, &cancelDelete)
	if !cancelDelete.Diagnostics.HasError() {
		t.Fatal("canceled template delete succeeded")
	}
	if updated, err := api.store.UpdateLightVMTemplateMetadata(ctx, template.ID, "error-template", "changed"); err != nil || updated.ID != template.ID {
		t.Fatalf("update template metadata = %+v, err = %v", updated, err)
	}

	groupResource := &lightVMGroupResource{configuredResource: configuredResource{client: api.client}}
	groupSchema := artifactSchema(t, groupResource)
	groupModel := lightVMGroupModel{
		ID: types.Int64Value(0), Name: types.StringValue("error-group"),
		Description: types.StringValue(""), TemplateVersionID: types.Int64Value(version.ID),
		DesiredCount: types.Int64Value(1), Paused: types.BoolNull(),
		WaitForReady: types.BoolValue(false), Timeout: types.StringNull(),
		ForceDestroy: types.BoolValue(false), DestroyTimeout: types.StringNull(),
	}
	unsetGroupCreate := resource.CreateResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Create(ctx, resource.CreateRequest{Plan: tfsdk.Plan{Schema: groupSchema}}, &unsetGroupCreate)
	if !unsetGroupCreate.Diagnostics.HasError() {
		t.Fatal("unset group create plan succeeded")
	}
	unsetGroupRead := resource.ReadResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Read(ctx, resource.ReadRequest{State: tfsdk.State{Schema: groupSchema}}, &unsetGroupRead)
	if !unsetGroupRead.Diagnostics.HasError() {
		t.Fatal("unset group read state succeeded")
	}
	unsetGroupUpdate := resource.UpdateResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Update(ctx, resource.UpdateRequest{
		Plan: tfsdk.Plan{Schema: groupSchema}, State: tfsdk.State{Schema: groupSchema},
	}, &unsetGroupUpdate)
	if !unsetGroupUpdate.Diagnostics.HasError() {
		t.Fatal("unset group update plan succeeded")
	}
	unsetGroupDelete := resource.DeleteResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Delete(ctx, resource.DeleteRequest{State: tfsdk.State{Schema: groupSchema}}, &unsetGroupDelete)
	if !unsetGroupDelete.Diagnostics.HasError() {
		t.Fatal("unset group delete state succeeded")
	}
	groupCreate := resource.CreateResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Create(ctx, resource.CreateRequest{Plan: planForModel(t, groupSchema, &groupModel)}, &groupCreate)
	if groupCreate.Diagnostics.HasError() {
		t.Fatalf("create group for error branches: %v", groupCreate.Diagnostics)
	}
	var createdGroup lightVMGroupModel
	_ = groupCreate.State.Get(ctx, &createdGroup)
	duplicateGroup := resource.CreateResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Create(ctx, resource.CreateRequest{Plan: planForModel(t, groupSchema, &groupModel)}, &duplicateGroup)
	if !duplicateGroup.Diagnostics.HasError() {
		t.Fatal("duplicate group create succeeded")
	}
	cancelGroupCreate := resource.CreateResponse{State: tfsdk.State{Schema: groupSchema}}
	groupResource.Create(canceledCtx, resource.CreateRequest{Plan: planForModel(t, groupSchema, &groupModel)}, &cancelGroupCreate)
	if !cancelGroupCreate.Diagnostics.HasError() {
		t.Fatal("canceled group create succeeded")
	}
	cancelGroupRead := resource.ReadResponse{State: stateForModel(t, groupSchema, &createdGroup)}
	groupResource.Read(canceledCtx, resource.ReadRequest{State: cancelGroupRead.State}, &cancelGroupRead)
	if !cancelGroupRead.Diagnostics.HasError() {
		t.Fatal("canceled group read succeeded")
	}
	cancelGroupUpdate := resource.UpdateResponse{State: stateForModel(t, groupSchema, &createdGroup)}
	groupResource.Update(canceledCtx, resource.UpdateRequest{
		Plan: planForModel(t, groupSchema, &createdGroup), State: cancelGroupUpdate.State,
	}, &cancelGroupUpdate)
	if !cancelGroupUpdate.Diagnostics.HasError() {
		t.Fatal("canceled group update succeeded")
	}
	cancelGroupDelete := resource.DeleteResponse{State: stateForModel(t, groupSchema, &createdGroup)}
	groupResource.Delete(canceledCtx, resource.DeleteRequest{State: cancelGroupDelete.State}, &cancelGroupDelete)
	if !cancelGroupDelete.Diagnostics.HasError() {
		t.Fatal("canceled group delete succeeded")
	}
	member, created, err := api.store.CreateGroupMemberIntent(ctx, createdGroup.ID.ValueInt64(), "member", version.ID, 1, "running")
	if err != nil || !created {
		t.Fatalf("member intent = %+v created=%v err=%v", member, created, err)
	}
	slowDelete := createdGroup
	slowDelete.DestroyTimeout = types.StringValue("20ms")
	slowDelete.ForceDestroy = types.BoolValue(true)
	slowDeleteResp := resource.DeleteResponse{State: stateForModel(t, groupSchema, &slowDelete)}
	groupResource.Delete(ctx, resource.DeleteRequest{State: slowDeleteResp.State}, &slowDeleteResp)
	if !slowDeleteResp.Diagnostics.HasError() {
		t.Fatal("delete wait timeout did not report an error")
	}
	// waitForLightVMGroup surface a non-ready group timeout.
	if err := waitForLightVMGroup(ctx, api.client, createdGroup.ID.ValueInt64(), 1, 20*time.Millisecond); err == nil {
		t.Fatal("waitForLightVMGroup timeout missing")
	}
}
