package gateway

import (
	"context"
	"fmt"
	"net/http"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/protobuf/proto"

	rookeryv1 "github.com/voidstarit/rookery/design/gen/rookery/v1"
)

var createdMethods = map[string]bool{
	"/rookery.v1.VMService/CreateVM":                                  true,
	"/rookery.v1.DiskService/CreateDisk":                              true,
	"/rookery.v1.DiskThrottleService/CreateDiskThrottleClass":         true,
	"/rookery.v1.MediaService/CreateMedia":                            true,
	"/rookery.v1.NetworkService/CreateNetwork":                        true,
	"/rookery.v1.NetworkService/CreateNetworkPipe":                    true,
	"/rookery.v1.InterfaceService/CreateInterface":                    true,
	"/rookery.v1.ACLService/CreateACL":                                true,
	"/rookery.v1.DHCPVNFService/CreateDHCPVNF":                        true,
	"/rookery.v1.DHCPVNFService/CreateDHCPStaticAssignment":           true,
	"/rookery.v1.DHCPVNFService/CreateDHCPOption":                     true,
	"/rookery.v1.DNSVNFService/CreateDNSVNF":                          true,
	"/rookery.v1.DNSVNFService/CreateDNSVNFRecord":                    true,
	"/rookery.v1.DNSVNFService/CreateDNSVNFForwarder":                 true,
	"/rookery.v1.NAT44VNFService/CreateNAT44VNF":                      true,
	"/rookery.v1.NAT44VNFService/CreateNAT44DNATRule":                 true,
	"/rookery.v1.BGPVNFService/CreateBGPVNF":                          true,
	"/rookery.v1.BGPVNFService/CreateBGPVNFAdvertisedPrefix":          true,
	"/rookery.v1.StorageBackendService/CreateStorageBackend":          true,
	"/rookery.v1.StorageBackendService/ImportDisks":                   true,
	"/rookery.v1.CaptureService/StartCapture":                         true,
	"/rookery.v1.RouteTableService/CreateRouteTable":                  true,
	"/rookery.v1.RouteTableService/CreateRoute":                       true,
	"/rookery.v1.HostService/CreateHostTap":                           true,
	"/rookery.v1.LightVMKernelService/CreateKernel":                   true,
	"/rookery.v1.LightVMInitramfsService/CreateInitramfs":             true,
	"/rookery.v1.LightVMService/CreateLightVM":                        true,
	"/rookery.v1.LightVMTemplateService/CreateLightVMTemplate":        true,
	"/rookery.v1.LightVMTemplateService/CreateLightVMTemplateVersion": true,
	"/rookery.v1.LightVMGroupService/CreateLightVMGroup":              true,
}

var noContentMethods = map[string]bool{
	"/rookery.v1.VMService/DeleteVM":                           true,
	"/rookery.v1.DiskThrottleService/DeleteDiskThrottleClass":  true,
	"/rookery.v1.MediaService/DeleteMedia":                     true,
	"/rookery.v1.NetworkService/DeleteNetwork":                 true,
	"/rookery.v1.NetworkService/DeleteNetworkPipe":             true,
	"/rookery.v1.InterfaceService/DeleteInterface":             true,
	"/rookery.v1.InterfaceService/ResetInterfaceCounters":      true,
	"/rookery.v1.ACLService/DeleteACL":                         true,
	"/rookery.v1.DHCPVNFService/DeleteDHCPVNF":                 true,
	"/rookery.v1.DHCPVNFService/DeleteDHCPStaticAssignment":    true,
	"/rookery.v1.DHCPVNFService/DeleteDHCPOption":              true,
	"/rookery.v1.DNSVNFService/DeleteDNSVNF":                   true,
	"/rookery.v1.DNSVNFService/DeleteDNSVNFRecord":             true,
	"/rookery.v1.DNSVNFService/DeleteDNSVNFForwarder":          true,
	"/rookery.v1.NAT44VNFService/DeleteNAT44VNF":               true,
	"/rookery.v1.NAT44VNFService/DeleteNAT44DNATRule":          true,
	"/rookery.v1.BGPVNFService/DeleteBGPVNF":                   true,
	"/rookery.v1.BGPVNFService/DeleteBGPVNFAdvertisedPrefix":   true,
	"/rookery.v1.StorageBackendService/DeleteStorageBackend":   true,
	"/rookery.v1.CaptureService/DeleteCaptureFile":             true,
	"/rookery.v1.TroubleshootService/ClearTrace":               true,
	"/rookery.v1.RouteTableService/DeleteRouteTable":           true,
	"/rookery.v1.RouteTableService/DeleteRoute":                true,
	"/rookery.v1.HostService/DeleteHostTap":                    true,
	"/rookery.v1.VMService/ResetVM":                            true,
	"/rookery.v1.VMService/CtrlAltDel":                         true,
	"/rookery.v1.LightVMKernelService/DeleteKernel":            true,
	"/rookery.v1.LightVMInitramfsService/DeleteInitramfs":      true,
	"/rookery.v1.LightVMService/DeleteLightVM":                 true,
	"/rookery.v1.LightVMTemplateService/DeleteLightVMTemplate": true,
}

// setLocationHeader sets Location to the REST path of the created resource, deriving the
// collection from the response type and ignoring types without a known path.
func setLocationHeader(method string, response proto.Message, writer http.ResponseWriter) {
	switch value := response.(type) {
	case *rookeryv1.VM:
		writer.Header().Set("Location", "/api/vms/"+value.GetId())
	case *rookeryv1.Disk:
		writer.Header().Set("Location", fmt.Sprintf("/api/disks/%d", value.GetId()))
	case *rookeryv1.DiskThrottleClass:
		writer.Header().Set("Location", fmt.Sprintf("/api/disk-throttle-classes/%d", value.GetId()))
	case *rookeryv1.Media:
		writer.Header().Set("Location", fmt.Sprintf("/api/media/%d", value.GetId()))
	case *rookeryv1.Network:
		writer.Header().Set("Location", fmt.Sprintf("/api/networks/%d", value.GetId()))
	case *rookeryv1.NetworkPipe:
		writer.Header().Set("Location", fmt.Sprintf("/api/network-pipes/%d", value.GetId()))
	case *rookeryv1.VirtualInterface:
		writer.Header().Set("Location", fmt.Sprintf("/api/interfaces/%d", value.GetId()))
	case *rookeryv1.ACL:
		writer.Header().Set("Location", fmt.Sprintf("/api/acls/%d", value.GetId()))
	case *rookeryv1.DHCPVNF:
		writer.Header().Set("Location", fmt.Sprintf("/api/dhcp-vnfs/%d", value.GetId()))
	case *rookeryv1.DHCPStaticAssignment:
		writer.Header().Set("Location", fmt.Sprintf("/api/dhcp-vnfs/%d/static-assignments/%d", value.GetVnfId(), value.GetId()))
	case *rookeryv1.DHCPOption:
		writer.Header().Set("Location", fmt.Sprintf("/api/dhcp-vnfs/%d/options/%d", value.GetVnfId(), value.GetId()))
	case *rookeryv1.DNSVNF:
		writer.Header().Set("Location", fmt.Sprintf("/api/dns-vnfs/%d", value.GetId()))
	case *rookeryv1.DNSRecord:
		writer.Header().Set("Location", fmt.Sprintf("/api/dns-vnfs/%d/records/%d", value.GetVnfId(), value.GetId()))
	case *rookeryv1.DNSForwarder:
		writer.Header().Set("Location", fmt.Sprintf("/api/dns-vnfs/%d/forwarders/%d", value.GetVnfId(), value.GetId()))
	case *rookeryv1.NAT44VNF:
		writer.Header().Set("Location", fmt.Sprintf("/api/nat44-vnfs/%d", value.GetId()))
	case *rookeryv1.DNATRule:
		writer.Header().Set("Location", fmt.Sprintf("/api/nat44-vnfs/%d/dnat-rules/%d", value.GetVnfId(), value.GetId()))
	case *rookeryv1.BGPVNF:
		writer.Header().Set("Location", fmt.Sprintf("/api/bgp-vnfs/%d", value.GetId()))
	case *rookeryv1.BGPPrefix:
		writer.Header().Set("Location", fmt.Sprintf("/api/bgp-vnfs/%d/advertised-prefixes/%d", value.GetVnfId(), value.GetId()))
	case *rookeryv1.StorageBackend:
		writer.Header().Set("Location", fmt.Sprintf("/api/storage-backends/%d", value.GetId()))
	case *rookeryv1.RouteTable:
		writer.Header().Set("Location", fmt.Sprintf("/api/route-tables/%d", value.GetId()))
	case *rookeryv1.Route:
		writer.Header().Set("Location", fmt.Sprintf("/api/routes/%d", value.GetId()))
	case *rookeryv1.HostTap:
		writer.Header().Set("Location", fmt.Sprintf("/api/host/taps/%d", value.GetId()))
	case *rookeryv1.LightVMKernel:
		writer.Header().Set("Location", fmt.Sprintf("/api/lightvm/kernels/%d", value.GetId()))
	case *rookeryv1.LightVMInitramfs:
		writer.Header().Set("Location", fmt.Sprintf("/api/lightvm/initramfs/%d", value.GetId()))
	case *rookeryv1.LightVM:
		writer.Header().Set("Location", "/api/lightvm/instances/"+value.GetId())
	case *rookeryv1.LightVMTemplate:
		writer.Header().Set("Location", fmt.Sprintf("/api/lightvm/templates/%d", value.GetId()))
	case *rookeryv1.LightVMTemplateVersion:
		writer.Header().Set("Location", fmt.Sprintf("/api/lightvm/templates/%d/versions/%d", value.GetTemplateId(), value.GetId()))
	case *rookeryv1.LightVMGroup:
		writer.Header().Set("Location", fmt.Sprintf("/api/lightvm/groups/%d", value.GetId()))
	}
}

// httpResponseStatus overrides the gateway status to 201 with a Location header for create
// RPCs, 204 for deletes, and 202 or 204 for disk deletes depending on acceptance. Nil
// responses and calls outside an RPC are left untouched.
func httpResponseStatus(ctx context.Context, writer http.ResponseWriter, response proto.Message) error {
	if response == nil {
		return nil
	}
	method, ok := runtime.RPCMethod(ctx)
	if !ok {
		return nil
	}
	switch value := response.(type) {
	case *rookeryv1.DeleteDiskResponse:
		if value.GetAccepted() {
			writer.WriteHeader(http.StatusAccepted)
		} else {
			writer.WriteHeader(http.StatusNoContent)
		}
		return nil
	case *rookeryv1.DeleteLightVMGroupResponse:
		if value.GetState() == "deleted" {
			writer.WriteHeader(http.StatusNoContent)
		} else {
			writer.WriteHeader(http.StatusAccepted)
		}
		return nil
	}
	switch {
	case createdMethods[method]:
		setLocationHeader(method, response, writer)
		writer.WriteHeader(http.StatusCreated)
	case noContentMethods[method]:
		writer.WriteHeader(http.StatusNoContent)
	}
	return nil
}
