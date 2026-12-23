package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	rookeryv1 "github.com/voidstarit/rookery/design/gen/rookery/v1"
	"github.com/voidstarit/rookery/internal/store"
)

func TestGatewayHTTPStatusAndFleetControllerHelpers(t *testing.T) {
	var nilGateway *Gateway
	if nilGateway.FleetController() != nil || nilGateway.GRPCAddress() != "" {
		t.Fatal("nil gateway helpers should return zero values")
	}
	st, kernel, initramfs := openCoverageGatewayStore(t)
	runtime := &fleetCoverageRuntime{running: map[string]bool{}}
	guard := fleetCoverageGuard{epoch: 1, ready: true}
	gw, err := New(st, coverageGatewayReadiness{ready: true},
		WithLightVMRuntime(runtime), WithFleetGuard(guard),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)
	if gw.FleetController() == nil {
		t.Fatal("gateway fleet controller is nil")
	}

	recorder := httptest.NewRecorder()
	setLocationHeader("/rookery.v1.LightVMTemplateService/CreateLightVMTemplate", &rookeryv1.LightVMTemplate{Id: 4}, recorder)
	if recorder.Header().Get("Location") != "/api/lightvm/templates/4" {
		t.Fatalf("template location = %q", recorder.Header().Get("Location"))
	}
	recorder = httptest.NewRecorder()
	setLocationHeader("/x", &rookeryv1.LightVMTemplateVersion{Id: 5, TemplateId: 4}, recorder)
	if recorder.Header().Get("Location") != "/api/lightvm/templates/4/versions/5" {
		t.Fatalf("version location = %q", recorder.Header().Get("Location"))
	}
	recorder = httptest.NewRecorder()
	setLocationHeader("/x", &rookeryv1.LightVMGroup{Id: 6}, recorder)
	if recorder.Header().Get("Location") != "/api/lightvm/groups/6" {
		t.Fatalf("group location = %q", recorder.Header().Get("Location"))
	}

	if err := httpResponseStatus(context.Background(), httptest.NewRecorder(), nil); err != nil {
		t.Fatal(err)
	}

	// LightVM service group-member edit/start guards.
	versionID := int64(0)
	template, version, err := st.CreateLightVMTemplate(context.Background(), "member-template", "", coverageProtoSpecSpec(kernel.ID, initramfs.ID))
	if err != nil {
		t.Fatal(err)
	}
	_ = template
	versionID = version.ID
	group, err := st.CreateLightVMGroup(context.Background(), store.LightVMGroup{
		Name: "member-group", TemplateVersionID: versionID, DesiredCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	member, created, err := st.CreateGroupMemberIntent(context.Background(), group.ID, "member", versionID, 1, "running")
	if err != nil || !created {
		t.Fatalf("member intent = %+v created=%v err=%v", member, created, err)
	}
	paused := true
	if _, err := st.UpdateLightVMGroup(context.Background(), group.ID, store.LightVMGroupUpdate{Paused: &paused}); err != nil {
		t.Fatal(err)
	}
	vm, err := st.CreateLightVM(context.Background(), store.LightVM{
		Name: "member-vm", VCPUs: 2, MemoryMB: 1024, KernelID: kernel.ID, InitramfsID: initramfs.ID,
		Image: coverageTemplateImage, GroupMemberID: &member.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := &lightVMService{store: st, runtime: runtime, mu: &sync.Mutex{}}
	if _, err := svc.UpdateLightVM(context.Background(), &rookeryv1.UpdateLightVMRequest{Id: vm.ID}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("update group member error = %v", err)
	}
	if _, err := svc.StartLightVM(context.Background(), &rookeryv1.StartLightVMRequest{Id: vm.ID}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("start paused group member error = %v", err)
	}
	if _, _, err := st.SetLightVMGroupDeleting(context.Background(), group.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartLightVM(context.Background(), &rookeryv1.StartLightVMRequest{Id: vm.ID}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("start deleting group member error = %v", err)
	}

	// Deleting a non-empty group returns 202 Accepted through the gateway.
	server := httptest.NewServer(gw.Handler)
	defer server.Close()
	request, err := http.NewRequest(http.MethodDelete, server.URL+"/api/lightvm/groups/"+itoaHelper(group.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("deleting non-empty group status = %d", response.StatusCode)
	}
}

func itoaHelper(value int64) string {
	return strconv.FormatInt(value, 10)
}
