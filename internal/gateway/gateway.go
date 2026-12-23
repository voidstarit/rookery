// Package gateway exposes generated gRPC services through grpc-gateway.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"github.com/rs/zerolog"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	rookeryv1 "github.com/voidstarit/rookery/design/gen/rookery/v1"
	"github.com/voidstarit/rookery/internal/fleet"
	"github.com/voidstarit/rookery/internal/kouja"
	"github.com/voidstarit/rookery/internal/lightvm"
	"github.com/voidstarit/rookery/internal/qemu"
	"github.com/voidstarit/rookery/internal/readiness"
	"github.com/voidstarit/rookery/internal/storage"
	"github.com/voidstarit/rookery/internal/store"
	"github.com/voidstarit/rookery/internal/vmstart"
)

// Readiness supplies the current host readiness state.
type Readiness interface {
	Status() readiness.Status
}

// Gateway owns an in-process gRPC server, a loopback client connection, and
// the generated HTTP gateway.
type Gateway struct {
	Handler http.Handler

	server          *grpc.Server
	conn            *grpc.ClientConn
	listener        net.Listener
	extraListeners  []net.Listener
	fleetController fleet.Reconciler
}

// Option customizes the gateway's gRPC listener.
type Option func(*options)

type options struct {
	grpcListener       net.Listener
	grpcExtraListeners []net.Listener
	vmController       VMController
	interfaceCounters  InterfaceCounterSource
	aclRuntime         ACLRuntime
	diskProvisioner    DiskProvisioner
	diskMutex          *sync.Mutex
	vmMutex            *sync.Mutex
	interfaceRuntime   InterfaceRuntime
	interfaceAddresses InterfaceAddressRuntime
	leaseCleaner       LeaseCleaner
	diagnostics        DiagnosticsRuntime
	networkRuntime     NetworkRuntime
	networkWriter      NetworkWriter
	logger             zerolog.Logger
	vppInterfaces      VPPInterfaceSource
	hostWriter         HostWriter
	hostTapWriter      HostTapWriter
	hostDevices        HostDeviceValidator
	hostDeviceLister   AttachableBlockDeviceLister
	vnfRuntime         VNFRuntime
	vnfStatusProvider  VNFStatusProvider
	vnfWriter          VNFWriter
	cgroup             CgroupRuntime
	lightvmDir         string
	lightvmRuntime     LightVMRuntime
	storageRegistry    *storage.Registry
	startPlanner       StartPlanner
	lightvmCoordinator *lightvm.StartCoordinator
	fleetGuard         fleet.Guard
	koujaClientFactory func(kouja.Config) (*kouja.Client, error)
}

// StartPlanner prepares VM and LightVM disk attachments before start.
type StartPlanner interface {
	Plan(ctx context.Context, vm store.VM) (qemu.StartPlan, error)
	PlanDisks(ctx context.Context, disks []store.VMDisk) (qemu.StartPlan, error)
}

// WithGRPCListener exposes the generated gRPC server on listener instead of an
// in-process bufconn listener. The HTTP gateway connects to the same listener.
func WithGRPCListener(listener net.Listener) Option {
	return func(opts *options) {
		opts.grpcListener = listener
	}
}

// WithExtraGRPCListener additionally serves the same gRPC services on another
// listener, for example a TLS listener that requires client certificates. The
// HTTP gateway continues to dial the primary listener (or the in-process
// bufconn listener when no primary listener is configured).
func WithExtraGRPCListener(listener net.Listener) Option {
	return func(opts *options) {
		if listener != nil {
			opts.grpcExtraListeners = append(opts.grpcExtraListeners, listener)
		}
	}
}

// WithVMController enables VM lifecycle and metrics RPCs.
func WithVMController(controller VMController) Option {
	return func(opts *options) {
		opts.vmController = controller
	}
}

// WithInterfaceCounters enables VPP interface counters in VM metrics.
func WithInterfaceCounters(source InterfaceCounterSource) Option {
	return func(opts *options) {
		opts.interfaceCounters = source
	}
}

// WithACLRuntime enables ACL writes and VPP ACL reconciliation.
func WithACLRuntime(runtime ACLRuntime) Option {
	return func(opts *options) {
		opts.aclRuntime = runtime
	}
}

// WithDiskProvisioner enables disk creation and deletion.
func WithDiskProvisioner(provisioner DiskProvisioner) Option {
	return func(opts *options) {
		opts.diskProvisioner = provisioner
	}
}

// WithStorageRegistry sets the storage driver registry used for remote disks.
func WithStorageRegistry(registry *storage.Registry) Option {
	return func(opts *options) {
		opts.storageRegistry = registry
	}
}

// WithStartPlanner sets the VM and LightVM start planner.
func WithStartPlanner(planner StartPlanner) Option {
	return func(opts *options) {
		opts.startPlanner = planner
	}
}

// WithLightVMStartCoordinator shares the LightVM start coordinator with API autostart.
func WithLightVMStartCoordinator(coordinator *lightvm.StartCoordinator) Option {
	return func(opts *options) {
		opts.lightvmCoordinator = coordinator
	}
}

// WithFleetGuard supplies the API-side VPP epoch guard to the fleet controller.
func WithFleetGuard(guard fleet.Guard) Option {
	return func(opts *options) {
		opts.fleetGuard = guard
	}
}

// WithKoujaClientFactory overrides kouja client construction, primarily for
// connection probes and tests.
func WithKoujaClientFactory(factory func(kouja.Config) (*kouja.Client, error)) Option {
	return func(opts *options) {
		opts.koujaClientFactory = factory
	}
}

// WithHostDeviceValidator overrides host block-device validation. Tests use it
// to exercise passthrough disk registration without a real block device.
func WithHostDeviceValidator(validator HostDeviceValidator) Option {
	return func(opts *options) {
		opts.hostDevices = validator
	}
}

// WithAttachableBlockDeviceLister overrides host block-device discovery. Tests
// use it to exercise the attachable-device response without real devices.
func WithAttachableBlockDeviceLister(lister AttachableBlockDeviceLister) Option {
	return func(opts *options) {
		opts.hostDeviceLister = lister
	}
}

// WithDiskMutex shares the host resource lock with the legacy API.
func WithDiskMutex(mutex *sync.Mutex) Option {
	return func(opts *options) {
		opts.diskMutex = mutex
	}
}

// WithVMMutex shares the VM lifecycle lock with the legacy API.
func WithVMMutex(mutex *sync.Mutex) Option {
	return func(opts *options) {
		opts.vmMutex = mutex
	}
}

// WithInterfaceRuntime enables VPP vhost-user interface creation and removal.
func WithInterfaceRuntime(runtime InterfaceRuntime) Option {
	return func(opts *options) {
		opts.interfaceRuntime = runtime
	}
}

// WithLeaseCleaner enables immediate DHCP lease cleanup when an interface is
// deleted.
func WithLeaseCleaner(cleaner LeaseCleaner) Option {
	return func(opts *options) {
		opts.leaseCleaner = cleaner
	}
}

// WithInterfaceAddressRuntime enables IPv4/IPv6 address management on
// Rookery-owned VPP interfaces.
func WithInterfaceAddressRuntime(runtime InterfaceAddressRuntime) Option {
	return func(opts *options) {
		opts.interfaceAddresses = runtime
	}
}

// WithDiagnosticsRuntime enables troubleshoot and capture RPCs.
func WithDiagnosticsRuntime(runtime DiagnosticsRuntime) Option {
	return func(opts *options) {
		opts.diagnostics = runtime
	}
}

// WithNetworkRuntime enables network creation and deletion.
func WithNetworkRuntime(runtime NetworkRuntime) Option {
	return func(opts *options) {
		opts.networkRuntime = runtime
	}
}

// WithNetworkWriter enables full network lifecycle deletion through internal/api.
func WithNetworkWriter(writer NetworkWriter) Option {
	return func(opts *options) {
		opts.networkWriter = writer
	}
}

// WithVNFRuntime enables DHCP lease and running-state views.
func WithVNFRuntime(runtime VNFRuntime) Option {
	return func(opts *options) {
		opts.vnfRuntime = runtime
	}
}

// WithVNFStatusProvider shares the legacy API's VNF status/NAT views.
func WithVNFStatusProvider(provider VNFStatusProvider) Option {
	return func(opts *options) {
		opts.vnfStatusProvider = provider
	}
}

// WithVNFWriter enables native VNF create/update/delete/restart operations.
func WithVNFWriter(writer VNFWriter) Option {
	return func(opts *options) {
		opts.vnfWriter = writer
	}
}

// WithCgroupRuntime enables host cgroup settings management.
func WithCgroupRuntime(runtime CgroupRuntime) Option {
	return func(opts *options) {
		opts.cgroup = runtime
	}
}

// WithLightVMStorageDir marks kernel paths inside dir as managed files that
// Rookery may delete when their inventory record is removed.
func WithLightVMStorageDir(dir string) Option {
	return func(opts *options) {
		opts.lightvmDir = dir
	}
}

// WithLightVMRuntime enables LightVM start/stop through QEMU.
func WithLightVMRuntime(runtime LightVMRuntime) Option {
	return func(opts *options) {
		opts.lightvmRuntime = runtime
	}
}

// WithLogger sets the gateway logger used by disk preparation scripts.
func WithLogger(logger zerolog.Logger) Option {
	return func(opts *options) {
		opts.logger = logger
	}
}

// WithVPPInterfaceSource lets the host-interface view correlate Linux NICs
// with their VPP host-interface counterparts.
func WithVPPInterfaceSource(source VPPInterfaceSource) Option {
	return func(opts *options) {
		opts.vppInterfaces = source
	}
}

// WithHostWriter enables attaching and detaching host interfaces in VPP.
func WithHostWriter(writer HostWriter) Option {
	return func(opts *options) {
		opts.hostWriter = writer
	}
}

// WithHostTapWriter enables persistent network-to-host taps.
func WithHostTapWriter(writer HostTapWriter) Option {
	return func(opts *options) {
		opts.hostTapWriter = writer
	}
}

// New builds the generated read-only gateway. By default it uses an in-process
// bufconn listener for tests and embedding. Use WithGRPCListener to expose gRPC
// on a real Unix or TCP socket.
func New(st *store.Store, ready Readiness, opts ...Option) (*Gateway, error) {
	options := &options{logger: zerolog.Nop()}
	for _, option := range opts {
		option(options)
	}
	if options.diskMutex == nil {
		options.diskMutex = &sync.Mutex{}
	}
	if options.vmMutex == nil {
		options.vmMutex = &sync.Mutex{}
	}
	if options.storageRegistry == nil {
		options.storageRegistry = storage.NewDefaultRegistry()
	}
	if options.startPlanner == nil {
		options.startPlanner = vmstart.NewPlanner(st, options.storageRegistry)
	}
	if options.lightvmCoordinator == nil {
		options.lightvmCoordinator = lightvm.NewStartCoordinator()
	}
	listener := options.grpcListener
	useBufconn := listener == nil
	if useBufconn {
		listener = bufconn.Listen(1 << 20)
	}
	server := grpc.NewServer(grpc.ChainUnaryInterceptor(errorLogInterceptor(options.logger), validationInterceptor))
	var cgroupUpdater CgroupUpdater
	if updater, ok := options.vmController.(CgroupUpdater); ok {
		cgroupUpdater = updater
	}
	system := &systemService{
		store: st, readiness: ready, cgroup: options.cgroup,
		vms: options.vmController, cgroupUpdater: cgroupUpdater,
	}
	if provider, ok := options.lightvmRuntime.(LightVMStatusProvider); ok {
		system.lightvmStatus = provider
	}
	vms := &vmService{store: st, runtime: options.vmController, counters: options.interfaceCounters, readiness: ready, resourceMu: options.diskMutex, mu: options.vmMutex, logger: options.logger, planner: options.startPlanner}
	disks := &diskService{store: st, runtime: options.diskProvisioner, readiness: ready, mu: options.diskMutex, logger: options.logger, hostDevices: options.hostDevices, registry: options.storageRegistry}
	diskThrottle := &diskThrottleService{store: st}
	media := &mediaService{store: st}
	networks := &networkService{store: st, runtime: options.networkRuntime, readiness: ready, writer: options.networkWriter, mu: options.diskMutex}
	interfaces := &interfaceService{store: st, runtime: options.aclRuntime, attachments: options.interfaceRuntime, addresses: options.interfaceAddresses, vms: options.vmController, counters: options.interfaceCounters, readiness: ready, resourceMu: options.diskMutex, runMu: options.vmMutex, leases: options.leaseCleaner}
	acls := &aclService{store: st, runtime: options.aclRuntime, readiness: ready}
	routeTables := &routeTableService{store: st, runtime: options.aclRuntime, readiness: ready}
	vnfs := &vnfService{store: st, runtime: options.vnfRuntime, statusProvider: options.vnfStatusProvider, writer: options.vnfWriter, logger: options.logger}
	backends := &storageBackendService{store: st, readiness: ready, disks: options.diskProvisioner, mu: options.diskMutex, registry: options.storageRegistry, newKoujaClient: options.koujaClientFactory}
	hostInterfaces := &hostService{source: options.vppInterfaces, store: st, writer: options.hostWriter, taps: options.hostTapWriter, devices: options.hostDeviceLister, addresses: options.interfaceAddresses, readiness: ready}
	troubleshoot := &troubleshootService{runtime: options.diagnostics, readiness: ready}
	captures := &captureService{runtime: options.diagnostics, readiness: ready}
	entityLabels := &labelService{store: st}
	kernels := &lightVMKernelService{store: st, storageDir: options.lightvmDir}
	initramfs := &lightVMInitramfsService{store: st, storageDir: options.lightvmDir}
	var artifactStorage *lightvm.Storage
	if strings.TrimSpace(options.lightvmDir) != "" {
		storage, storageErr := lightvm.NewStorage(options.lightvmDir, 0)
		if storageErr != nil {
			return nil, storageErr
		}
		artifactStorage = storage
	}
	artifacts := &lightVMArtifactService{storage: artifactStorage}
	lightvms := &lightVMService{
		store: st, runtime: options.lightvmRuntime, counters: options.interfaceCounters,
		mu: options.vmMutex, resourceMu: options.diskMutex, planner: options.startPlanner,
		startCoordinator: options.lightvmCoordinator,
	}
	fleetController := newFleetController(st, options.fleetGuard, lightvms, disks, interfaces)
	templates := &lightVMTemplateService{store: st}
	groups := &lightVMGroupService{store: st, waker: fleetController}
	rookeryv1.RegisterSystemServiceServer(server, system)
	rookeryv1.RegisterVMServiceServer(server, vms)
	rookeryv1.RegisterDiskServiceServer(server, disks)
	rookeryv1.RegisterDiskThrottleServiceServer(server, diskThrottle)
	rookeryv1.RegisterMediaServiceServer(server, media)
	rookeryv1.RegisterNetworkServiceServer(server, networks)
	rookeryv1.RegisterInterfaceServiceServer(server, interfaces)
	rookeryv1.RegisterACLServiceServer(server, acls)
	rookeryv1.RegisterRouteTableServiceServer(server, routeTables)
	rookeryv1.RegisterDHCPVNFServiceServer(server, vnfs)
	rookeryv1.RegisterDNSVNFServiceServer(server, vnfs)
	rookeryv1.RegisterNAT44VNFServiceServer(server, vnfs)
	rookeryv1.RegisterBGPVNFServiceServer(server, vnfs)
	rookeryv1.RegisterStorageBackendServiceServer(server, backends)
	rookeryv1.RegisterHostServiceServer(server, hostInterfaces)
	rookeryv1.RegisterTroubleshootServiceServer(server, troubleshoot)
	rookeryv1.RegisterCaptureServiceServer(server, captures)
	rookeryv1.RegisterLabelServiceServer(server, entityLabels)
	rookeryv1.RegisterLightVMKernelServiceServer(server, kernels)
	rookeryv1.RegisterLightVMInitramfsServiceServer(server, initramfs)
	rookeryv1.RegisterLightVMArtifactServiceServer(server, artifacts)
	rookeryv1.RegisterLightVMServiceServer(server, lightvms)
	rookeryv1.RegisterLightVMTemplateServiceServer(server, templates)
	rookeryv1.RegisterLightVMGroupServiceServer(server, groups)
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, healthServer)
	reflection.Register(server)

	go func() {
		_ = server.Serve(listener)
	}()
	for _, extra := range options.grpcExtraListeners {
		go func(listener net.Listener) {
			_ = server.Serve(listener)
		}(extra)
	}

	dialTarget := listener.Addr().String()
	dialOptions := []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	if useBufconn {
		dialTarget = "passthrough:///rookery-gateway"
		dialOptions = append(dialOptions, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.(*bufconn.Listener).DialContext(ctx)
		}))
	}
	conn, err := grpc.NewClient(dialTarget, dialOptions...)
	if err != nil {
		server.Stop()
		_ = listener.Close()
		for _, extra := range options.grpcExtraListeners {
			_ = extra.Close()
		}
		return nil, err
	}

	mux := runtime.NewServeMux(
		runtime.WithMarshalerOption(runtime.MIMEWildcard, newNumericJSONMarshaler()),
		runtime.WithErrorHandler(errorHandler),
		runtime.WithForwardResponseOption(httpResponseStatus),
		runtime.WithForwardResponseRewriter(rewriteNativeResponses),
		runtime.WithMetadata(consoleAccessRequestMetadata),
	)
	ctx := context.Background()
	registrations := []func(context.Context, *runtime.ServeMux, *grpc.ClientConn) error{
		rookeryv1.RegisterSystemServiceHandler,
		rookeryv1.RegisterVMServiceHandler,
		rookeryv1.RegisterDiskServiceHandler,
		rookeryv1.RegisterDiskThrottleServiceHandler,
		rookeryv1.RegisterMediaServiceHandler,
		rookeryv1.RegisterNetworkServiceHandler,
		rookeryv1.RegisterInterfaceServiceHandler,
		rookeryv1.RegisterACLServiceHandler,
		rookeryv1.RegisterRouteTableServiceHandler,
		rookeryv1.RegisterDHCPVNFServiceHandler,
		rookeryv1.RegisterDNSVNFServiceHandler,
		rookeryv1.RegisterNAT44VNFServiceHandler,
		rookeryv1.RegisterBGPVNFServiceHandler,
		rookeryv1.RegisterStorageBackendServiceHandler,
		rookeryv1.RegisterHostServiceHandler,
		rookeryv1.RegisterTroubleshootServiceHandler,
		rookeryv1.RegisterCaptureServiceHandler,
		rookeryv1.RegisterLabelServiceHandler,
		rookeryv1.RegisterLightVMKernelServiceHandler,
		rookeryv1.RegisterLightVMInitramfsServiceHandler,
		rookeryv1.RegisterLightVMServiceHandler,
		rookeryv1.RegisterLightVMTemplateServiceHandler,
		rookeryv1.RegisterLightVMGroupServiceHandler,
	}
	for _, register := range registrations {
		if err := register(ctx, mux, conn); err != nil {
			_ = conn.Close()
			server.Stop()
			_ = listener.Close()
			for _, extra := range options.grpcExtraListeners {
				_ = extra.Close()
			}
			return nil, err
		}
	}

	return &Gateway{
		Handler: mux, server: server, conn: conn,
		listener: listener, extraListeners: options.grpcExtraListeners,
		fleetController: fleetController,
	}, nil
}

// FleetController returns the gateway fleet reconciler for the API worker.
func (g *Gateway) FleetController() fleet.Reconciler {
	if g == nil {
		return nil
	}
	return g.fleetController
}

// GRPCAddress returns the address of the exposed gRPC listener.
func (g *Gateway) GRPCAddress() string {
	if g == nil || g.listener == nil {
		return ""
	}
	return g.listener.Addr().String()
}

// Close stops the loopback gRPC server and client.
func (g *Gateway) Close() {
	if g == nil {
		return
	}
	if g.conn != nil {
		_ = g.conn.Close()
	}
	if g.server != nil {
		g.server.Stop()
	}
	if g.listener != nil {
		_ = g.listener.Close()
	}
	for _, listener := range g.extraListeners {
		_ = listener.Close()
	}
}

// errorLogInterceptor logs every failed RPC with its gRPC method, status code,
// and underlying error. The request logger only records the HTTP status, so
// without this the cause of a 500 (for example a failed QEMU start) is lost.
func errorLogInterceptor(logger zerolog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		response, err := handler(ctx, req)
		if err != nil {
			logger.Error().
				Str("method", info.FullMethod).
				Str("code", status.Code(err).String()).
				Err(err).
				Msg("API request failed")
		}
		return response, err
	}
}

// validationInterceptor rejects requests whose generated Validate method fails, mapping the
// failure to codes.InvalidArgument before the handler runs.
func validationInterceptor(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if validator, ok := req.(interface{ Validate() error }); ok {
		if err := validator.Validate(); err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
	}
	return handler(ctx, req)
}

// rewriteNativeResponses replaces the response of the reset and Ctrl+Alt+Del RPCs with an
// empty message, matching the native handlers that return no payload.
func rewriteNativeResponses(ctx context.Context, response proto.Message) (interface{}, error) {
	if method, ok := runtime.RPCMethod(ctx); ok {
		switch method {
		case "/rookery.v1.VMService/ResetVM", "/rookery.v1.VMService/CtrlAltDel":
			return &emptypb.Empty{}, nil
		}
	}
	return response, nil
}

// forwardedProtoMetadataKey carries the scheme of the HTTP request into the
// in-process gRPC handlers so responses can include absolute WebSocket URLs.
const forwardedProtoMetadataKey = "x-rookery-forwarded-proto"

// consoleAccessRequestMetadata records the request scheme in gRPC metadata, preferring a
// valid X-Forwarded-Proto header over the connection's TLS state so handlers can build
// absolute WebSocket URLs.
func consoleAccessRequestMetadata(_ context.Context, req *http.Request) metadata.MD {
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}
	if forwarded := strings.TrimSpace(req.Header.Get("X-Forwarded-Proto")); forwarded == "http" || forwarded == "https" {
		scheme = forwarded
	}
	return metadata.Pairs(forwardedProtoMetadataKey, scheme)
}

// errorHandler writes a JSON error body using the HTTP status for the gRPC code, mapping
// Unimplemented to 405 and falling back to a generic message if marshaling fails.
func errorHandler(_ context.Context, _ *runtime.ServeMux, _ runtime.Marshaler, w http.ResponseWriter, _ *http.Request, err error) {
	st := status.Convert(err)
	payload, marshalErr := json.Marshal(map[string]string{"error": st.Message()})
	if marshalErr != nil {
		payload = []byte(`{"error":"request failed"}`)
	}
	httpStatus := runtime.HTTPStatusFromCode(st.Code())
	if st.Code() == codes.Unimplemented {
		httpStatus = http.StatusMethodNotAllowed
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(httpStatus)
	_, _ = w.Write(payload)
}

type systemService struct {
	rookeryv1.UnimplementedSystemServiceServer
	store         *store.Store
	readiness     Readiness
	cgroup        CgroupRuntime
	vms           VMController
	cgroupUpdater CgroupUpdater
	lightvmStatus LightVMStatusProvider
}

// LightVMStatusProvider reports whether external LightVM tooling is present.
type LightVMStatusProvider interface {
	LightVMStatus() (ready bool, state, detail string)
}

// GetHealth pings the database and reports "ok", returning Unavailable when the store cannot be
// reached.
func (s *systemService) GetHealth(ctx context.Context, _ *rookeryv1.GetHealthRequest) (*rookeryv1.HealthResponse, error) {
	if err := s.store.Ping(ctx); err != nil {
		return nil, status.Error(codes.Unavailable, "database unavailable")
	}
	return &rookeryv1.HealthResponse{Status: "ok"}, nil
}

// GetStatus returns the readiness snapshot with thin-pool, VPP, LightVM, and both startup script
// statuses, marking a component unavailable when its provider is unset or its store read fails.
func (s *systemService) GetStatus(ctx context.Context, _ *rookeryv1.GetStatusRequest) (*rookeryv1.StatusResponse, error) {
	current := s.readiness.Status()
	response := &rookeryv1.StatusResponse{Ready: current.Ready}
	if current.CheckedAt != nil {
		response.CheckedAt = timestamppb.New(*current.CheckedAt)
	}
	response.ThinPool = thinPoolStatus(current.ThinPool)
	response.Vpp = vppStatus(current.VPP)
	if s.lightvmStatus == nil {
		response.Lightvm = &rookeryv1.ComponentStatus{
			State: "unavailable", Detail: "LightVM runtime is not configured",
		}
	} else {
		ready, state, detail := s.lightvmStatus.LightVMStatus()
		response.Lightvm = &rookeryv1.ComponentStatus{Ready: ready, State: state, Detail: detail}
	}
	if script, err := s.store.GetStartupScript(ctx); err != nil {
		response.RookeryStartupScript = &rookeryv1.StartupScriptStatus{Status: "unavailable"}
	} else {
		response.RookeryStartupScript = startupScriptStatus(script)
	}
	if script, err := s.store.GetVPPStartupScript(ctx); err != nil {
		response.VppStartupScript = &rookeryv1.StartupScriptStatus{Status: "unavailable"}
	} else {
		response.VppStartupScript = startupScriptStatus(script)
	}
	return response, nil
}

// thinPoolStatus converts a readiness thin-pool snapshot to proto, leaving CheckedAt unset
// when the pool was never checked.
func thinPoolStatus(value readiness.ThinPoolStatus) *rookeryv1.ThinPoolStatus {
	result := &rookeryv1.ThinPoolStatus{
		Ready: value.Ready, State: value.State, Detail: value.Detail,
		Vg: value.VG, Name: value.Name,
	}
	if value.CheckedAt != nil {
		result.CheckedAt = timestamppb.New(*value.CheckedAt)
	}
	return result
}

// vppStatus converts a readiness VPP snapshot to proto, leaving CheckedAt unset when VPP was
// never checked.
func vppStatus(value readiness.VPPStatus) *rookeryv1.VPPStatus {
	result := &rookeryv1.VPPStatus{
		Ready: value.Ready, State: value.State, Detail: value.Detail, Socket: value.Socket,
	}
	if value.CheckedAt != nil {
		result.CheckedAt = timestamppb.New(*value.CheckedAt)
	}
	return result
}

type vmService struct {
	rookeryv1.UnimplementedVMServiceServer
	store      *store.Store
	runtime    VMController
	counters   InterfaceCounterSource
	readiness  Readiness
	resourceMu *sync.Mutex
	mu         *sync.Mutex
	logger     zerolog.Logger
	planner    StartPlanner
}

// ListVMs returns every VM with its attached disks and interfaces, mapping a store failure to
// Internal.
func (s *vmService) ListVMs(ctx context.Context, _ *rookeryv1.ListVMsRequest) (*rookeryv1.ListVMsResponse, error) {
	vms, err := s.store.ListVMs(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, "could not list VMs")
	}
	response := &rookeryv1.ListVMsResponse{Vms: make([]*rookeryv1.VM, 0, len(vms))}
	for _, vm := range vms {
		response.Vms = append(response.Vms, s.vmToProto(ctx, vm))
	}
	return response, nil
}

// GetVM returns one VM with its related records, mapping a missing VM to NotFound and other
// store errors to Internal.
func (s *vmService) GetVM(ctx context.Context, request *rookeryv1.GetVMRequest) (*rookeryv1.VM, error) {
	vm, err := s.store.GetVM(ctx, request.GetId())
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, status.Error(codes.NotFound, "vm not found")
	case err != nil:
		return nil, status.Error(codes.Internal, "could not read VM")
	default:
		return s.vmToProto(ctx, vm), nil
	}
}

// vmToProto maps a stored VM and its attached disks, boot media, and interfaces to the API
// representation, omitting zero timestamps.
func vmToProto(vm store.VM) *rookeryv1.VM {
	result := &rookeryv1.VM{
		Id:             vm.ID,
		Name:           vm.Name,
		Description:    vm.Description,
		Status:         vm.Status,
		Vcpus:          int32(vm.VCPUs),
		MemoryMb:       int32(vm.MemoryMB),
		DiskId:         vm.DiskID,
		BootMediaId:    vm.BootMediaID,
		ConsoleEnabled: vm.ConsoleEnabled,
	}
	if !vm.CreatedAt.IsZero() {
		result.CreatedAt = timestamppb.New(vm.CreatedAt)
	}
	if !vm.UpdatedAt.IsZero() {
		result.UpdatedAt = timestamppb.New(vm.UpdatedAt)
	}
	if vm.Disk != nil {
		result.Disk = vmDiskToProto(*vm.Disk)
	}
	for _, disk := range vm.Disks {
		result.Disks = append(result.Disks, vmDiskToProto(disk))
		result.DiskIds = append(result.DiskIds, disk.ID)
	}
	if vm.BootMedia != nil {
		result.BootMedia = &rookeryv1.VMMedia{
			Id: vm.BootMedia.ID, Name: vm.BootMedia.Name, Path: vm.BootMedia.Path, SizeBytes: vm.BootMedia.SizeBytes,
		}
	}
	for _, iface := range vm.Interfaces {
		result.Interfaces = append(result.Interfaces, &rookeryv1.VMInterface{
			Id: iface.ID, Name: iface.Name, NetworkId: iface.NetworkID, NetworkName: iface.NetworkName,
			SocketPath: iface.SocketPath, Mac: iface.MAC, SwIfIndex: iface.SwIfIndex,
			IngressAclName: iface.IngressACLName, EgressAclName: iface.EgressACLName,
		})
	}
	result.CgroupClass = vm.CgroupClass
	return result
}

// vmDiskToProto converts one stored disk to proto, defaulting ThrottleClassId to 0 when no
// throttle class is attached.
func vmDiskToProto(disk store.VMDisk) *rookeryv1.VMDisk {
	classID := int64(0)
	if disk.ThrottleClassID != nil {
		classID = *disk.ThrottleClassID
	}
	return &rookeryv1.VMDisk{
		Id: disk.ID, Name: disk.Name, SizeGb: int32(disk.SizeGB), SizeBytes: disk.SizeBytes,
		StorageBackendId: disk.StorageBackendID, StorageBackendName: disk.StorageBackendName,
		Vg: disk.VG, ThinPool: disk.ThinPool, Device: disk.Device, Source: disk.Source,
		Protocol: disk.Protocol, Serial: disk.Serial, ReadOnly: disk.ReadOnly,
		ThrottleClassId: classID, ThrottleClassName: disk.ThrottleClassName,
	}
}
