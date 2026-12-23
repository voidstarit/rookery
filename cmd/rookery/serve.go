package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/voidstarit/rookery/internal/api"
	"github.com/voidstarit/rookery/internal/cgroup"
	"github.com/voidstarit/rookery/internal/config"
	"github.com/voidstarit/rookery/internal/gateway"
	"github.com/voidstarit/rookery/internal/host"
	"github.com/voidstarit/rookery/internal/lifecycle"
	"github.com/voidstarit/rookery/internal/lightvm"
	"github.com/voidstarit/rookery/internal/logging"
	"github.com/voidstarit/rookery/internal/pki"
	"github.com/voidstarit/rookery/internal/qemu"
	"github.com/voidstarit/rookery/internal/readiness"
	"github.com/voidstarit/rookery/internal/storage"
	"github.com/voidstarit/rookery/internal/store"
	"github.com/voidstarit/rookery/internal/vmstart"
	"github.com/voidstarit/rookery/internal/vnfd"
)

// runServe loads configuration, opens the store, and starts the HTTP, gRPC,
// gateway, and mTLS listeners plus background workers. It blocks until a
// listener fails or a signal arrives, then shuts down gracefully; setup errors
// return before listening.
func runServe(args []string) error {
	file, err := config.Load(config.Path(args))
	if err != nil {
		return err
	}
	apiCfg := config.API{}
	if file.API != nil {
		apiCfg = *file.API
	}
	checkIntervalDefault, err := config.Duration(apiCfg.CheckInterval, 10*time.Second)
	if err != nil {
		return err
	}
	autostartBatchDelayDefault, err := config.Duration(apiCfg.AutostartBatchDelay, api.DefaultAutostartBatchDelay)
	if err != nil {
		return err
	}
	autostartBatchSizeDefault := api.DefaultAutostartBatchSize
	if apiCfg.AutostartBatchSize != nil {
		autostartBatchSizeDefault = *apiCfg.AutostartBatchSize
	}

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.String("config", config.Path(args), "YAML configuration file (or ROOKERY_CONFIG)")
	var hostCfg hostFlags
	hostCfg.register(fs, apiCfg)

	addr := fs.String("addr", config.EnvString(apiCfg.Addr, "ROOKERY_ADDR", "127.0.0.1:8080"), "HTTP listen address")
	gatewayAddr := fs.String("gateway-addr", config.EnvString(apiCfg.GatewayAddr, "ROOKERY_GATEWAY_ADDR", ""), "optional grpc-gateway HTTP listen address")
	grpcAddr := fs.String("grpc-addr", config.EnvString(apiCfg.GRPCAddr, "ROOKERY_GRPC_ADDR", ""), "optional gRPC listen address")
	dbPath := fs.String("db", config.EnvString(apiCfg.DB, "ROOKERY_DB", "rookery.db"), "SQLite database path")
	rateLimitValue := fs.String("rate-limit", config.EnvFloat(apiCfg.RateLimit, "ROOKERY_RATE_LIMIT", "3"), "global HTTP request rate limit in requests per second (0 disables)")
	dhcpTransport := fs.String("dhcp-transport", config.EnvString(apiCfg.DHCPTransport, "ROOKERY_DHCP_TRANSPORT", "memif"), "DHCP VNF transport: memif or tap")
	vnfAddr := fs.String("vnf-addr", config.EnvString(apiCfg.VNFAddr, "ROOKERY_VNF_ADDR", "unix:///run/rookery/vnfs.sock"), "VNF daemon control address (unix:///path or tcp://host:port)")
	checkInterval := fs.Duration("check-interval", checkIntervalDefault, "readiness check interval")
	autostartBatchSizeValue := fs.String("autostart-batch-size", config.EnvDefault("ROOKERY_AUTOSTART_BATCH_SIZE", strconv.Itoa(autostartBatchSizeDefault)), "desired-running VMs and LightVMs started per autostart batch")
	autostartBatchDelayValue := fs.String("autostart-batch-delay", config.EnvDefault("ROOKERY_AUTOSTART_BATCH_DELAY", autostartBatchDelayDefault.String()), "wait between autostart batches (0 disables)")
	qemuBin := fs.String("qemu-bin", config.EnvString(apiCfg.QEMUBin, "ROOKERY_QEMU_BIN", qemu.DefaultBinary), "QEMU system emulator binary")
	runDir := fs.String("run-dir", config.EnvString(apiCfg.RunDir, "ROOKERY_RUN_DIR", qemu.DefaultRunDir), "directory for QEMU pid files and VNC sockets")
	lightvmDir := fs.String("lightvm-dir", config.EnvString(apiCfg.LightVMDir, "ROOKERY_LIGHTVM_DIR", lightvm.DefaultDir), "directory for uploaded LightVM kernels and initramfs files")
	buildahBin := fs.String("buildah-bin", config.EnvString(apiCfg.BuildahBin, "ROOKERY_BUILDAH_BIN", "buildah"), "buildah binary for LightVM image management")
	virtiofsdBin := fs.String("virtiofsd-bin", config.EnvString(apiCfg.VirtiofsdBin, "ROOKERY_VIRTIOFSD_BIN", lightvm.DefaultVirtiofsdBinary()), "virtiofsd binary for LightVM rootfs sharing (defaults next to the rookery binary)")
	cgroupRoot := fs.String("cgroup-root", config.EnvString(apiCfg.CgroupRoot, "ROOKERY_CGROUP_ROOT", cgroup.DefaultRoot), "cgroup v2 parent for QEMU resource limits")
	memifDir := fs.String("memif-dir", config.EnvString(apiCfg.MemifDir, "ROOKERY_MEMIF_DIR", "/run/rookery/memif"), "directory for VNF memif sockets")
	vhostDir := fs.String("vhost-dir", config.EnvString(apiCfg.VhostDir, "ROOKERY_VHOST_DIR", host.DefaultVhostDir), "directory for VPP vhost-user sockets")
	logLevel := fs.String("log-level", config.EnvString(apiCfg.LogLevel, "ROOKERY_LOG_LEVEL", "info"), "log level: trace, debug, info, warn, error")
	logFormat := fs.String("log-format", config.EnvString(apiCfg.LogFormat, "ROOKERY_LOG_FORMAT", "console"), "log format: console or json")
	mtlsAddr := fs.String("mtls-addr", config.EnvString(apiCfg.MTLSAddr, "ROOKERY_MTLS_ADDR", ":8443"), "public mTLS API listen address (empty disables)")
	pkiDir := fs.String("pki-dir", config.EnvString(apiCfg.PKIDir, "ROOKERY_PKI_DIR", "/var/lib/rookery/pki"), "directory for the mTLS CA and server certificate")
	pkiMode := fs.String("pki-mode", config.EnvString(apiCfg.PKIMode, "ROOKERY_PKI_MODE", string(pki.ModeManaged)), "PKI mode: managed (create/renew) or existing (load provisioned files)")
	pkiCACert := fs.String("pki-ca-cert", config.EnvString(apiCfg.PKICACert, "ROOKERY_PKI_CA_CERT", ""), "CA certificate file (default <pki-dir>/ca.pem)")
	pkiCAKey := fs.String("pki-ca-key", config.EnvString(apiCfg.PKICAKey, "ROOKERY_PKI_CA_KEY", ""), "CA private key file (default <pki-dir>/ca-key.pem)")
	pkiServerCert := fs.String("pki-server-cert", config.EnvString(apiCfg.PKIServerCert, "ROOKERY_PKI_SERVER_CERT", ""), "server certificate file (default <pki-dir>/server.pem)")
	pkiServerKey := fs.String("pki-server-key", config.EnvString(apiCfg.PKIServerKey, "ROOKERY_PKI_SERVER_KEY", ""), "server private key file (default <pki-dir>/server-key.pem)")
	pkiClientDir := fs.String("pki-client-dir", config.EnvString(apiCfg.PKIClientDir, "ROOKERY_PKI_CLIENT_DIR", ""), "directory of allowlisted client certificate PEM files (empty accepts any CA-signed client)")
	mtlsSANs := fs.String("mtls-sans", config.EnvString(apiCfg.MTLSSANs, "ROOKERY_MTLS_SANS", ""), "comma-separated extra DNS/IP SANs for the mTLS server certificate (managed mode only)")
	grpcMTLSAddr := fs.String("grpc-mtls-addr", config.EnvString(apiCfg.GRPCMTLSAddr, "ROOKERY_GRPC_MTLS_ADDR", ":9443"), "public mTLS gRPC listen address (empty disables)")

	fs.Usage = func() {
		fmt.Fprint(fs.Output(), "Usage: rookery serve [flags]\n\n"+
			"Start the VM management API and embedded UI. The server starts even\n"+
			"when prerequisites are unavailable; creation is blocked until ready.\n\nFlags:\n")
		fs.PrintDefaults()
	}

	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *checkInterval <= 0 {
		return errors.New("-check-interval must be positive")
	}
	autostartBatchSize, err := strconv.Atoi(strings.TrimSpace(*autostartBatchSizeValue))
	if err != nil || autostartBatchSize < 1 {
		return fmt.Errorf("-autostart-batch-size must be a positive integer, got %q", *autostartBatchSizeValue)
	}
	autostartBatchDelay, err := time.ParseDuration(strings.TrimSpace(*autostartBatchDelayValue))
	if err != nil || autostartBatchDelay < 0 {
		return fmt.Errorf("-autostart-batch-delay must be a non-negative duration, got %q", *autostartBatchDelayValue)
	}

	vg, thinPool, vppSocket, err := hostCfg.resolve()
	if err != nil {
		return err
	}

	rateLimit, err := strconv.ParseFloat(strings.TrimSpace(*rateLimitValue), 64)
	if err != nil || math.IsNaN(rateLimit) || math.IsInf(rateLimit, 0) || rateLimit < 0 {
		return fmt.Errorf("-rate-limit must be a non-negative number, got %q", *rateLimitValue)
	}
	transport := strings.ToLower(strings.TrimSpace(*dhcpTransport))
	if transport != "tap" && transport != "memif" {
		return fmt.Errorf("-dhcp-transport must be tap or memif, got %q", *dhcpTransport)
	}

	logger, err := logging.Setup(logging.Options{Level: *logLevel, Format: *logFormat, Service: "rookery"})
	if err != nil {
		return err
	}

	if rateLimit <= 0 {
		logger.Warn().Float64("rate_limit_rps", rateLimit).Msg("HTTP rate limiting disabled")
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	if vg != "" && thinPool != "" {
		if _, err := st.EnsureDefaultStorageBackend(context.Background(), vg, thinPool); err != nil {
			return fmt.Errorf("bootstrap storage backend: %w", err)
		}
	} else {
		backends, err := st.ListStorageBackends(context.Background())
		if err != nil {
			return fmt.Errorf("list storage backends: %w", err)
		}
		for _, backend := range backends {
			if backend.Driver == "lvm-thin" && backend.Config.VG != "" && backend.Config.ThinPool != "" {
				vg = backend.Config.VG
				thinPool = backend.Config.ThinPool
				break
			}
		}
		if vg == "" {
			thinPool = ""
		}
	}

	cgroupManager := cgroup.New(*cgroupRoot)
	cgroupSettings, err := st.GetCgroupSettings(context.Background())
	if err != nil {
		return fmt.Errorf("load cgroup settings: %w", err)
	}
	if err := cgroupManager.Configure(cgroupSettings.Settings); err != nil {
		logger.Warn().Err(err).Str("cgroup_root", *cgroupRoot).Msg("could not apply cgroup settings")
	}

	qemuRunner, err := qemu.New(*qemuBin, *runDir, qemu.WithCgroupManager(cgroupManager))
	if err != nil {
		return fmt.Errorf("prepare qemu: %w", err)
	}
	networkRunner, err := host.NewVPPNetwork(vppSocket, *vhostDir)
	if err != nil {
		return fmt.Errorf("prepare VPP networking: %w", err)
	}
	vnfClient, err := vnfd.NewClient(*vnfAddr, logger)
	if err != nil {
		return fmt.Errorf("prepare VNF daemon client: %w", err)
	}
	defer vnfClient.Close()

	manager := readiness.NewManager(
		readiness.Config{
			VG:        vg,
			ThinPool:  thinPool,
			VPPSocket: vppSocket,
		},
		host.NewChecker(),
		logger,
		*checkInterval,
	)

	diskRunner := host.NewLVM()
	storageRegistry := storage.NewDefaultRegistry()
	startPlanner := vmstart.NewPlanner(st, storageRegistry)
	diskReclaimer := storage.NewReclaimer(st, storageRegistry, logger)
	apiServer := api.New(st, manager, diskRunner, qemuRunner, networkRunner, vnfClient, networkRunner, logger)
	apiServer.ConfigureAutostartBudget(autostartBatchSize, autostartBatchDelay)
	apiServer.ConfigureStartPlanner(startPlanner)
	lightvmStorage, err := lightvm.NewStorage(*lightvmDir, lightvm.DefaultMaxUploadBytes)
	if err != nil {
		return fmt.Errorf("prepare LightVM storage: %w", err)
	}
	apiServer.ConfigureLightVM(lightvmStorage)
	lightvmRuntime, err := lightvm.NewRuntime(qemuRunner, *buildahBin, *virtiofsdBin, *runDir, logger)
	if err != nil {
		return fmt.Errorf("prepare LightVM runtime: %w", err)
	}
	apiServer.ConfigureLightVMRuntime(lightvmRuntime)
	lightvmCoordinator := lightvm.NewStartCoordinator()
	apiServer.ConfigureLightVMStartCoordinator(lightvmCoordinator)
	apiServer.ConfigureMemifDHCP(transport == "memif", *memifDir)
	apiServer.SetVPPSocket(vppSocket)
	var pkiManager *pki.Manager
	if strings.TrimSpace(*mtlsAddr) != "" || strings.TrimSpace(*grpcMTLSAddr) != "" {
		extraSANs := make([]string, 0)
		for _, san := range strings.Split(*mtlsSANs, ",") {
			if san = strings.TrimSpace(san); san != "" {
				extraSANs = append(extraSANs, san)
			}
		}
		pkiManager, err = pki.Open(pki.Config{
			Dir:            *pkiDir,
			Mode:           pki.Mode(*pkiMode),
			CACertFile:     *pkiCACert,
			CAKeyFile:      *pkiCAKey,
			ServerCertFile: *pkiServerCert,
			ServerKeyFile:  *pkiServerKey,
			ClientDir:      *pkiClientDir,
		}, st, extraSANs, logger)
		if err != nil {
			return fmt.Errorf("prepare mTLS certificates: %w", err)
		}
		apiServer.ConfigurePKI(pkiManager)
	}
	lifecycleService := lifecycle.New(st, apiServer, apiServer.ResourceMutex())

	gatewayOptions := []gateway.Option{
		gateway.WithLogger(logger),
		gateway.WithVPPInterfaceSource(networkRunner),
		gateway.WithVMController(qemuRunner),
		gateway.WithInterfaceCounters(networkRunner),
		gateway.WithACLRuntime(networkRunner),
		gateway.WithDiskProvisioner(diskRunner),
		gateway.WithStorageRegistry(storageRegistry),
		gateway.WithStartPlanner(startPlanner),
		gateway.WithDiskMutex(apiServer.ResourceMutex()),
		gateway.WithVMMutex(apiServer.RunMutex()),
		gateway.WithInterfaceRuntime(networkRunner),
		gateway.WithInterfaceAddressRuntime(networkRunner),
		gateway.WithLeaseCleaner(apiServer),
		gateway.WithHostWriter(networkRunner),
		gateway.WithHostTapWriter(lifecycleService),
		gateway.WithDiagnosticsRuntime(networkRunner),
		gateway.WithNetworkRuntime(networkRunner), gateway.WithNetworkWriter(lifecycleService),
		gateway.WithVNFRuntime(vnfClient),
		gateway.WithVNFStatusProvider(apiServer),
		gateway.WithVNFWriter(lifecycleService),
		gateway.WithCgroupRuntime(cgroupManager),
		gateway.WithLightVMStorageDir(lightvmStorage.Dir()),
		gateway.WithLightVMRuntime(lightvmRuntime),
		gateway.WithLightVMStartCoordinator(lightvmCoordinator),
		gateway.WithFleetGuard(apiServer),
	}
	var grpcListener net.Listener
	if *grpcAddr != "" {
		listener, err := net.Listen("tcp", *grpcAddr)
		if err != nil {
			return fmt.Errorf("listen gRPC: %w", err)
		}
		grpcListener = listener
		gatewayOptions = append(gatewayOptions, gateway.WithGRPCListener(listener))
	}
	var grpcMTLSListener net.Listener
	if pkiManager != nil && strings.TrimSpace(*grpcMTLSAddr) != "" {
		listener, err := net.Listen("tcp", *grpcMTLSAddr)
		if err != nil {
			if grpcListener != nil {
				_ = grpcListener.Close()
			}
			return fmt.Errorf("listen mTLS gRPC: %w", err)
		}
		grpcMTLSListener = tls.NewListener(listener, pkiManager.TLSConfig())
		gatewayOptions = append(gatewayOptions, gateway.WithExtraGRPCListener(grpcMTLSListener))
	}
	gatewayRuntime, err := gateway.New(st, manager, gatewayOptions...)
	if err != nil {
		if grpcListener != nil {
			_ = grpcListener.Close()
		}
		if grpcMTLSListener != nil {
			_ = grpcMTLSListener.Close()
		}
		return fmt.Errorf("prepare grpc-gateway: %w", err)
	}
	defer gatewayRuntime.Close()
	apiServer.SetFleetController(gatewayRuntime.FleetController())
	gatewayHandler := apiServer.LogRequests(api.SecurityHeaders(gatewayRuntime.Handler))
	gatewayHandler = api.LightVMStartDeadline(gatewayHandler)
	// The public gateway listeners do not expose the native UI handler, but
	// they do expose the token-authenticated LightVM console WebSocket.
	gatewayWebSocketHandler := apiServer.LogRequests(api.SecurityHeaders(
		api.ConsoleWebSocketHandler(gatewayRuntime.Handler, apiServer.ConsoleAccessHandler())))
	gatewayWebSocketHandler = api.LightVMStartDeadline(gatewayWebSocketHandler)
	rateLimiter := api.NewPathRateLimiter(rateLimit)

	var mtlsHTTP *http.Server
	if pkiManager != nil && strings.TrimSpace(*mtlsAddr) != "" {
		mtlsHTTP = &http.Server{
			Addr:              *mtlsAddr,
			Handler:           rateLimiter.Middleware(gatewayWebSocketHandler),
			TLSConfig:         pkiManager.TLSConfig(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}

	var gatewayHTTP *http.Server
	if *gatewayAddr != "" {
		gatewayHTTP = &http.Server{
			Addr:              *gatewayAddr,
			Handler:           rateLimiter.Middleware(gatewayWebSocketHandler),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           rateLimiter.Middleware(api.CutoverHandler(gatewayHandler, apiServer.NativeHandler())),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go manager.Run(ctx)
	go diskReclaimer.Run(ctx)
	go apiServer.RunLightVMEphemeralReaper(ctx)
	go apiServer.RunInfrastructureReconciler(ctx)
	go apiServer.RunFleetReconciler(ctx)

	servers := []*http.Server{srv}
	if gatewayHTTP != nil {
		servers = append(servers, gatewayHTTP)
	}
	if mtlsHTTP != nil {
		servers = append(servers, mtlsHTTP)
	}
	serveErr := make(chan error, len(servers))
	for _, server := range servers {
		go func(server *http.Server) {
			if server == mtlsHTTP {
				serveErr <- server.ListenAndServeTLS("", "")
				return
			}
			serveErr <- server.ListenAndServe()
		}(server)
	}

	grpcAddress := ""
	if grpcListener != nil {
		grpcAddress = gatewayRuntime.GRPCAddress()
	}
	logger.Info().
		Str("addr", httpURL(*addr)).
		Str("gateway_addr", *gatewayAddr).
		Str("grpc_addr", grpcAddress).
		Str("mtls_addr", *mtlsAddr).
		Str("grpc_mtls_addr", *grpcMTLSAddr).
		Str("pki_dir", *pkiDir).
		Str("pki_mode", *pkiMode).
		Str("database", *dbPath).
		Str("vg", vg).
		Str("thin_pool", thinPool).
		Str("vpp_socket", vppSocket).
		Str("qemu_bin", *qemuBin).
		Str("run_dir", *runDir).
		Str("cgroup_root", *cgroupRoot).
		Str("memif_dir", *memifDir).
		Str("vhost_dir", *vhostDir).
		Str("vnf_dir", filepath.Join(*runDir, "vnfs")).
		Str("vnf_backend", "coredhcp").
		Float64("rate_limit_rps", rateLimit).
		Str("rate_limit_scope", "path").
		Int("autostart_batch_size", autostartBatchSize).
		Dur("autostart_batch_delay", autostartBatchDelay).
		Str("dhcp_transport", transport).
		Msg("rookery API listening")

	var runErr error
	select {
	case err := <-serveErr:
		runErr = err
	case <-ctx.Done():
		logger.Info().Msg("shutdown requested")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, server := range servers {
		if err := server.Shutdown(shutdownCtx); err != nil && runErr == nil {
			runErr = fmt.Errorf("graceful shutdown: %w", err)
		}
	}
	for range servers {
		if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) && runErr == nil {
			runErr = err
		}
	}

	if runErr != nil && !errors.Is(runErr, http.ErrServerClosed) {
		return fmt.Errorf("listen: %w", runErr)
	}
	logger.Info().Msg("stopped")
	return nil
}

// httpURL renders a listen address as a clickable local URL, treating a leading
// colon as localhost.
func httpURL(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "http://localhost" + addr
	}
	return "http://" + addr
}
