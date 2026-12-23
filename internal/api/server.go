// Package api exposes the HTTP API and embedded management UI.
package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"github.com/voidstarit/rookery/internal/fleet"
	"github.com/voidstarit/rookery/internal/host"
	"github.com/voidstarit/rookery/internal/lightvm"
	"github.com/voidstarit/rookery/internal/pki"
	"github.com/voidstarit/rookery/internal/qemu"
	"github.com/voidstarit/rookery/internal/readiness"
	"github.com/voidstarit/rookery/internal/store"
)

// Readiness reports whether host prerequisites for VM creation are available.
type Readiness interface {
	Ready() bool
	Status() readiness.Status
}

// DiskProvisioner creates and deletes thin-LVM volumes for disk records.
type DiskProvisioner interface {
	CreateThinVolume(ctx context.Context, vg, thinPool, name string, sizeGB int) error
	DeleteThinVolume(ctx context.Context, vg, name string) error
	ListThinVolumes(ctx context.Context, vg, thinPool string) ([]host.ThinVolume, error)
}

// VMController starts and stops QEMU processes and reports their VNC sockets.
type VMController interface {
	Start(ctx context.Context, vm store.VM) error
	Stop(ctx context.Context, vmID string) error
	Reset(ctx context.Context, vmID string) error
	SendCtrlAltDel(ctx context.Context, vmID string) error
	Running(vmID string) bool
	VNCSocket(vmID string) string
	Metrics(vmID string) (qemu.Metrics, error)
}

// StartPlanner prepares remote attachments for VM and LightVM starts.
type StartPlanner interface {
	Plan(ctx context.Context, vm store.VM) (qemu.StartPlan, error)
	PlanDisks(ctx context.Context, disks []store.VMDisk) (qemu.StartPlan, error)
}

// LightVMController starts and stops QEMU processes for LightVM definitions.
type LightVMController interface {
	PrepareLightVM(ctx context.Context, vm store.LightVM) (lightvm.PreparedLightVM, error)
	StartPreparedLightVM(ctx context.Context, prepared *lightvm.PreparedLightVM, vm store.LightVM, plan qemu.StartPlan) error
	CleanupPreparedLightVM(ctx context.Context, prepared lightvm.PreparedLightVM) error
	StopQEMULightVM(ctx context.Context, id string) error
	CleanupStoppedLightVM(ctx context.Context, id string) error
	RunState(ctx context.Context, id string) (string, error)
	RunningLightVM(id string) bool
	LightVMConsoleSocket(id string, consoleID int64) string
}

// NetworkProvisioner manages VPP bridge domains, vhost-user interfaces, and
// DHCP tap interfaces.
type NetworkProvisioner interface {
	CreateBridgeDomain(ctx context.Context, name string, reserved []uint32) (uint32, error)
	CreatePipe(ctx context.Context, bdA, bdB uint32) (host.PipeRuntime, error)
	EnsurePipe(ctx context.Context, instance, bdA, bdB uint32) (host.PipeRuntime, error)
	DeletePipe(ctx context.Context, instance, parentSwIfIndex uint32) error
	EnsureBridgeDomain(ctx context.Context, bdID uint32, name string) error
	DeleteBridgeDomain(ctx context.Context, bdID uint32) error
	CreateVhostUser(ctx context.Context, name, mac string, bdID uint32) (socketPath string, swIfIndex uint32, err error)
	EnsureVhostUser(ctx context.Context, name, mac string, bdID uint32) (socketPath string, swIfIndex uint32, err error)
	DeleteVhostUser(ctx context.Context, swIfIndex uint32) error
	CreateTap(ctx context.Context, hostName, gatewayCIDR string, bdID uint32, tableID uint32) (uint32, error)
	EnsureHostTap(ctx context.Context, name string, bdID uint32, ipv4Address string) (uint32, error)
	DeleteHostTapByName(ctx context.Context, name string) error
	CreateMemif(ctx context.Context, hostName, socketPath string, ifID uint32, mac net.HardwareAddr, bdID uint32) (uint32, error)
	EnsureMemif(ctx context.Context, hostName, socketPath string, ifID uint32, mac net.HardwareAddr, bdID uint32) (uint32, error)
	DeleteMemif(ctx context.Context, swIfIndex uint32) error
	DeleteMemifByName(ctx context.Context, hostName string) error
	EnsureRouteTable(ctx context.Context, tableID uint32, ipv6 bool, name string) error
	DeleteRouteTable(ctx context.Context, tableID uint32, ipv6 bool) error
	SetInterfaceRouteTable(ctx context.Context, swIfIndex uint32, ipv6 bool, tableID uint32) error
	InterfaceRouteTable(ctx context.Context, swIfIndex uint32, ipv6 bool) (uint32, error)
	AddInterfaceAddress(ctx context.Context, name, cidr string) error
	DelInterfaceAddress(ctx context.Context, name, cidr string) error
	EnableDHCPClient(ctx context.Context, name string) error
	DisableDHCPClient(ctx context.Context, name string) error
	DelInterfaceIPv4(ctx context.Context, name, cidr string) error
	AddRoute(ctx context.Context, tableID uint32, ipv6 bool, prefix, nextHop, egressName string, swIfIndex uint32, preference uint32) error
	AddRouteSpec(ctx context.Context, spec host.RouteSpec) error
	DeleteRoute(ctx context.Context, tableID uint32, ipv6 bool, prefix string) error
	DeleteTap(ctx context.Context, swIfIndex uint32) error
	Ping(ctx context.Context) error
	Identity() (string, error)
	InterfaceCounters(ctx context.Context, names []string) (map[string]host.InterfaceCounters, error)
	VPPNodeGraph(ctx context.Context) (host.VPPGraph, error)
	ACLInterfaceCounters(ctx context.Context) ([]host.ACLInterfaceCounters, error)
	VPPInterfaces(ctx context.Context) ([]host.VPPInterface, error)
	StartPacketCapture(ctx context.Context, options host.PacketCaptureOptions) (host.PacketCaptureStatus, error)
	StopPacketCapture(ctx context.Context) (host.PacketCaptureStatus, error)
	PacketCaptureStatus(ctx context.Context) (host.PacketCaptureStatus, error)
	ListPacketCaptures() ([]host.PacketCaptureFile, error)
	OpenPacketCapture(name string) (io.ReadSeekCloser, host.PacketCaptureFile, error)
	DeletePacketCapture(name string) error
	EnsureVPPACL(ctx context.Context, aclID int64, rules []store.ACLRule) (uint32, error)
	DeleteVPPACL(ctx context.Context, index uint32) error
	SetInterfaceACLs(ctx context.Context, swIfIndex uint32, ingress, egress []uint32) error
}

// NAT44Provisioner configures VPP NAT44 and the BVI/outside interfaces.
type NAT44Provisioner interface {
	EnsureBVI(ctx context.Context, networkID int64, bdID uint32) (string, uint32, error)
	DeleteBVIByName(ctx context.Context, name string) error
	AddInterfaceIPv4(ctx context.Context, name, cidr string) error
	EnsureHostInterface(ctx context.Context, nic string) (string, error)
	ApplyNAT44(ctx context.Context, bviName, outsideName, outsideAddress, outsideGateway, pool string) error
	RemoveNAT44(ctx context.Context, bviName, outsideName, pool string) error
	ApplyNAT44StaticMappings(ctx context.Context, outsideName string, vnfID int64, rules []store.DNATRule) error
	RemoveNAT44StaticMappings(ctx context.Context, outsideName string, vnfID int64) error
	NAT44Sessions(ctx context.Context) ([]string, error)
}

// VNFManager runs type-specific network functions (DHCP, DNS, NAT44, BGP) per VNF.
type VNFManager interface {
	Start(ctx context.Context, vnf store.VNF, hostIf string) error
	StartMemif(ctx context.Context, vnf store.VNF, socketPath string, ifID uint32) error
	StartShared(ctx context.Context, vnf store.VNF, socketPath string, ifID uint32, address, ipv6Address string) error
	Stop(ctx context.Context, vnf store.VNF, removeLeases bool) error
	Running(ctx context.Context, vnf store.VNF) bool
	// ReloadVNF swaps the running runtime's configuration in place, keeping the
	// process, listener, and lease file. It returns nil when the runtime is not
	// running; the VNF then stays degraded until the next start.
	ReloadVNF(ctx context.Context, vnf store.VNF) error
	Leases(ctx context.Context, vnfID int64) ([]store.VNFLease, error)
	RemoveLeases(ctx context.Context, vnfID int64, clientIDs []string) (int, error)
	DNSRecords(ctx context.Context, vnfID int64) ([]host.DNSRecordView, error)
	BGPStatus(ctx context.Context, vnfID int64) (host.BGPStatus, error)
	CleanupLegacyNetwork(networkID int64)
	ResetRuntime(ctx context.Context) error
}

// Server holds the dependencies shared by the HTTP handlers.
type Server struct {
	store     *store.Store
	readiness Readiness
	disks     DiskProvisioner
	vms       VMController
	lightvms  LightVMController
	networks  NetworkProvisioner
	vnfs      VNFManager
	nat       NAT44Provisioner
	pki       *pki.Manager
	lightvm   *lightvm.Storage
	logger    zerolog.Logger
	handler   http.Handler

	natMu      sync.Mutex
	natRunning map[int64]bool

	vnfSpecsMu       sync.Mutex
	vnfSpecsSynced   bool
	pendingVNFMu     sync.Mutex
	pendingVNFResync map[int64]struct{}
	resyncMu         sync.Mutex
	resyncing        bool

	memifDHCP bool
	memifDir  string

	vppSocket          string
	rookeryStartupOnce sync.Once
	vppStartupMu       sync.Mutex
	startPlanner       StartPlanner
	lightvmCoordinator *lightvm.StartCoordinator
	lightVMStartCtx    context.Context

	fleetController fleet.Reconciler
	fleetEpoch      atomic.Uint64
	fleetReady      atomic.Bool

	autostartConfigured bool
	autostartBatchSize  int
	autostartBatchDelay time.Duration
	autostartStateMu    sync.Mutex
	autostartRunning    bool
	autostartPending    bool

	// resourceMu serializes host provisioning (disks, bridge domains, vhost
	// interfaces) with VM attachment so resources cannot be removed mid-operation.
	resourceMu sync.Mutex

	// runMu serializes start/stop requests for a consistent runtime state.
	runMu sync.Mutex
}

// RunMutex returns the lock that serializes VM lifecycle operations. The
// grpc-gateway shares it while both listeners are active.
func (s *Server) RunMutex() *sync.Mutex {
	return &s.runMu
}

// ResourceMutex returns the lock that serializes host resource provisioning.
func (s *Server) ResourceMutex() *sync.Mutex {
	return &s.resourceMu
}

// ConfigureMemifDHCP enables the memif transport for DHCPv4 VNFs and sets the
// directory where VPP creates memif socket files.
func (s *Server) ConfigureMemifDHCP(enabled bool, dir string) {
	s.memifDHCP = enabled
	s.memifDir = dir
}

// ConfigureLightVM wires managed LightVM file storage into the native upload
// endpoints. Uploads stay on the local listener; inventory records use the
// gateway API.
func (s *Server) ConfigureLightVM(storage *lightvm.Storage) {
	s.lightvm = storage
}

// ConfigureLightVMRuntime wires the QEMU LightVM lifecycle into startup and
// VPP-restart reconciliation.
func (s *Server) ConfigureLightVMRuntime(controller LightVMController) {
	s.lightvms = controller
}

// ConfigureStartPlanner wires remote disk preparation into autostart.
func (s *Server) ConfigureStartPlanner(planner StartPlanner) {
	s.startPlanner = planner
}

// ConfigureLightVMStartCoordinator shares LightVM start serialization with the gateway.
func (s *Server) ConfigureLightVMStartCoordinator(coordinator *lightvm.StartCoordinator) {
	s.lightvmCoordinator = coordinator
	if s.lightvmCoordinator == nil {
		s.lightvmCoordinator = lightvm.NewStartCoordinator()
	}
}

// SetVPPSocket records the VPP binary API socket exposed to network startup
// scripts. It is optional and is passed through as ROOKERY_VPP_SOCKET.
func (s *Server) SetVPPSocket(socket string) {
	s.vppSocket = socket
}

// newServer builds a Server from the injected dependencies and initializes the
// NAT44 running map, leaving the HTTP handler for the caller to install.
func newServer(st *store.Store, ready Readiness, disks DiskProvisioner, vms VMController, networks NetworkProvisioner, vnfs VNFManager, nat NAT44Provisioner, logger zerolog.Logger) *Server {
	return &Server{store: st, readiness: ready, disks: disks, vms: vms, networks: networks, vnfs: vnfs, nat: nat, logger: logger, natRunning: make(map[int64]bool)}
}

// New returns the API server with only the protocol-native routes used by
// serve.
func New(st *store.Store, ready Readiness, disks DiskProvisioner, vms VMController, networks NetworkProvisioner, vnfs VNFManager, nat NAT44Provisioner, logger zerolog.Logger) *Server {
	s := newServer(st, ready, disks, vms, networks, vnfs, nat, logger)
	s.handler = s.NativeHandler()
	return s
}

// ServeHTTP delegates API requests to the server's configured handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

const lightVMConsoleAccessPathPrefix = "/ws/lightvm-console/"

// redactRequestPath keeps console-access bearer tokens out of request logs.
func redactRequestPath(path string) string {
	if strings.HasPrefix(path, lightVMConsoleAccessPathPrefix) {
		return lightVMConsoleAccessPathPrefix + "[redacted]"
	}
	return path
}

// internalError logs the request with its redacted path and replies with a
// generic 500 so internal details are not exposed to the client.
func (s *Server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error().Str("method", r.Method).Str("path", redactRequestPath(r.URL.Path)).Err(err).Msg("request failed")
	writeError(w, http.StatusInternalServerError, "internal server error")
}

// writeJSON sets the JSON content type, writes the status code, and encodes
// payload; encode errors after the header are ignored.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

type errorResponse struct {
	Error string `json:"error"`
}

// writeError sends message in the standard JSON error envelope with the given
// HTTP status.
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

// SecurityHeaders applies the API's standard security headers. It is exported
// for the grpc-gateway listener, which uses the same browser-facing policy.
func SecurityHeaders(next http.Handler) http.Handler {
	return securityHeaders(next)
}

// securityHeaders applies the CSP, frame, referrer, and content-type headers,
// allowing inline styles only for the standalone LightVM console page, where
// xterm.js needs them.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		styleSource := "'self'"
		// xterm.js injects its terminal/cursor styles into the document. The
		// standalone LightVM console page needs inline styles for the cursor
		// layer and user-selected theme variables; keep the exception scoped to
		// that page instead of relaxing the inventory UI.
		if r.URL.Path == "/lightvm-console.html" {
			styleSource = "'self' 'unsafe-inline'"
		}
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; "+
				"img-src 'self' data:; style-src "+styleSource+"; script-src 'self'; "+
				"connect-src 'self' ws: wss:; frame-src 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

type responseRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

// WriteHeader records the first status code and forwards it; later calls are
// ignored so the logged status matches the wire status.
func (r *responseRecorder) WriteHeader(status int) {
	if r.status != 0 {
		return
	}
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Write counts the bytes written and records an implicit 200 when no status was
// set yet.
func (r *responseRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += n
	return n, err
}

// Unwrap exposes the wrapped ResponseWriter for http.ResponseController.
func (r *responseRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// Hijack lets WebSocket upgrades take over the connection.
func (r *responseRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	if r.status == 0 {
		r.status = http.StatusSwitchingProtocols
	}
	return hijacker.Hijack()
}

// Flush forwards streaming responses.
func (r *responseRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// logRequests wraps next with a response recorder and emits one info log per
// request with method, redacted path, status, bytes, and duration.
func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &responseRecorder{ResponseWriter: w}

		next.ServeHTTP(recorder, r)

		if recorder.status == 0 {
			recorder.status = http.StatusOK
		}
		path := redactRequestPath(r.URL.Path)
		s.logger.Info().
			Str("method", r.Method).
			Str("path", path).
			Int("status", recorder.status).
			Int("bytes", recorder.bytes).
			Dur("duration", time.Since(start).Round(time.Microsecond)).
			Msg("request")
	})
}

// recoverPanic converts handler panics into a logged 500 response, re-panicking
// http.ErrAbortHandler so deliberate streamed aborts stay silent.
func (s *Server) recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler {
				panic(recovered)
			}

			s.logger.Error().
				Str("method", r.Method).
				Str("path", redactRequestPath(r.URL.Path)).
				Str("panic", fmt.Sprint(recovered)).
				Str("stack", string(debug.Stack())).
				Msg("panic serving request")
			writeError(w, http.StatusInternalServerError, "internal server error")
		}()

		next.ServeHTTP(w, r)
	})
}
