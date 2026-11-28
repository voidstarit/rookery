package host

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	coredhcpconfig "github.com/coredhcp/coredhcp/config"
	coredhcpserver "github.com/coredhcp/coredhcp/server"
	"github.com/insomniacslk/dhcp/dhcpv6"
	"github.com/rs/zerolog/log"

	"github.com/voidstarit/rookery/internal/store"
)

const (
	vnfStopTimeout   = 3 * time.Second
	defaultDHCPPort  = 67
	maxDHCPRangeSize = 65536
	coreDHCPv6Port   = 547
	coreDHCPv4Plugin = "rookery-coredhcp"
	coreDHCPv6Plugin = "rookery-coredhcp6"
)

// VNFManager runs one CoreDHCP server instance per network function.
type VNFManager struct {
	Dir       string
	LegacyDir string
	Port      int

	mu          sync.Mutex
	servers     map[int64]*managedVNF
	shared      map[int64]*sharedNetwork
	routeWriter BGPRouteWriter

	dnsMu           sync.Mutex
	dnsRuntimes     map[int64]*dnsHandler
	dhcpConfigs     map[int64]store.VNF
	dnsSyncStop     chan struct{}
	dnsSyncStart    sync.Once
	dnsSyncStopOnce sync.Once
}

type managedVNF struct {
	vnfType   string
	servers   *coredhcpserver.Servers
	memif     *memifDHCPv4
	bgp       *bgpInstance
	bgpMemif  *bgpMemifRuntime
	shared    *sharedNetwork
	hostIf    string
	networkID int64
	done      chan struct{}
}

type leaseRecord struct {
	ClientID string    `json:"client_id"`
	Address  string    `json:"address"`
	Expires  time.Time `json:"expires"`
	Hostname string    `json:"hostname,omitempty"`
}

type leaseFile struct {
	Leases []leaseRecord `json:"leases"`
}

// NewVNFManager returns a manager storing VNF leases under runDir/vnfs.
func NewVNFManager(runDir string) (*VNFManager, error) {
	if strings.TrimSpace(runDir) == "" {
		runDir = "/run/rookery"
	}
	abs, err := filepath.Abs(runDir)
	if err != nil {
		return nil, fmt.Errorf("resolve VNF run directory: %w", err)
	}
	dir := filepath.Join(abs, "vnfs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create VNF directory: %w", err)
	}

	ensureCoreDHCPPlugin()
	ensureCoreDHCPv6Plugin()
	ensureCoreDHCPLivePlugins()

	return &VNFManager{
		Dir:         dir,
		LegacyDir:   filepath.Join(abs, "dhcp"),
		Port:        defaultDHCPPort,
		servers:     make(map[int64]*managedVNF),
		shared:      make(map[int64]*sharedNetwork),
		dnsRuntimes: make(map[int64]*dnsHandler),
		dhcpConfigs: make(map[int64]store.VNF),
		dnsSyncStop: make(chan struct{}),
	}, nil
}

// SetBGPRouteWriter wires the BGP runtime to the VPP FIB so learned routes
// can be installed in the configured target table.
func (m *VNFManager) SetBGPRouteWriter(writer BGPRouteWriter) {
	m.routeWriter = writer
}

// Start configures the VNF tap and starts the type-specific server.
func (m *VNFManager) Start(ctx context.Context, vnf store.VNF, hostIf string) error {
	if vnf.ID < 1 {
		return errors.New("invalid VNF id")
	}
	if !store.ValidVNFType(vnf.Type) {
		return fmt.Errorf("unsupported VNF type %q", vnf.Type)
	}
	hostIf = strings.TrimSpace(hostIf)
	if hostIf == "" {
		return errors.New("tap interface name is required")
	}

	if vnf.Type == store.VNFTypeBGP {
		return m.startBGPTap(ctx, vnf, hostIf)
	}
	if vnf.Type == store.VNFTypeDNS {
		return errors.New("DNS VNFs must use the shared memif transport")
	}

	leasePath := m.leasePath(vnf.ID)
	var cfg *coredhcpconfig.Config
	var err error
	switch vnf.Type {
	case store.VNFTypeDHCPv4:
		cfg, err = buildDHCPv4Config(vnf, hostIf, leasePath, m.port())
	case store.VNFTypeDHCPv6:
		cfg, err = buildDHCPv6Config(vnf, hostIf, leasePath)
	}
	if err != nil {
		return err
	}

	// Stop an old instance after validating the new configuration but keep the
	// lease file so a configuration change can reuse still-valid leases.
	if err := m.stop(ctx, vnf.ID, false); err != nil {
		return err
	}
	m.CleanupLegacyNetwork(vnf.NetworkID)

	if err := waitForLink(ctx, hostIf, 3*time.Second); err != nil {
		return err
	}
	tapCIDR := strings.TrimSpace(vnf.Config.Gateway)
	if strings.TrimSpace(vnf.Config.BindIP) != "" {
		tapCIDR = strings.TrimSpace(vnf.Config.BindIP)
	}
	if out, err := runIP(ctx, "addr", "replace", tapCIDR, "dev", hostIf); err != nil {
		return fmt.Errorf("configure VNF tap address: %w: %s", err, out)
	}
	if out, err := runIP(ctx, "link", "set", "up", "dev", hostIf); err != nil {
		return fmt.Errorf("bring VNF tap up: %w: %s", err, out)
	}

	servers, err := coredhcpserver.Start(cfg)
	if err != nil {
		return fmt.Errorf("start %s on %s: %w", vnf.Type, hostIf, err)
	}

	log.Info().
		Int64("vnf_id", vnf.ID).
		Str("type", vnf.Type).
		Str("interface", hostIf).
		Str("gateway", vnf.Config.Gateway).
		Str("range_start", vnf.Config.RangeStart).
		Str("range_end", vnf.Config.RangeEnd).
		Str("leases", leasePath).
		Msg("VNF started")

	managed := &managedVNF{vnfType: vnf.Type, servers: servers, hostIf: hostIf, done: make(chan struct{})}
	go func() {
		err := servers.Wait()
		if err != nil && !errors.Is(err, net.ErrClosed) {
			log.Error().Int64("vnf_id", vnf.ID).Str("type", vnf.Type).Str("interface", hostIf).Err(err).Msg("VNF stopped")
		}
		close(managed.done)
	}()

	m.mu.Lock()
	if m.servers == nil {
		m.servers = make(map[int64]*managedVNF)
	}
	m.servers[vnf.ID] = managed
	m.mu.Unlock()
	m.registerDHCPConfig(vnf)
	return nil
}

// StartMemif starts a userspace DHCPv4 server on a VPP memif slave. VPP must
// already have created the memif master and its socket at socketPath.
func (m *VNFManager) StartMemif(ctx context.Context, vnf store.VNF, socketPath string, ifID uint32) error {
	if vnf.ID < 1 {
		return errors.New("invalid VNF id")
	}
	if vnf.Type == store.VNFTypeBGP {
		if err := m.stop(ctx, vnf.ID, false); err != nil {
			return err
		}
		runtime, err := startBGPMemif(ctx, vnf, socketPath, ifID, m.routeWriter)
		if err != nil {
			return err
		}
		m.mu.Lock()
		if m.servers == nil {
			m.servers = make(map[int64]*managedVNF)
		}
		m.servers[vnf.ID] = &managedVNF{vnfType: vnf.Type, bgpMemif: runtime, done: make(chan struct{})}
		m.mu.Unlock()
		return nil
	}
	if vnf.Type != store.VNFTypeDHCPv4 {
		return fmt.Errorf("memif transport only supports DHCPv4 and BGP, got %q", vnf.Type)
	}
	socketPath = strings.TrimSpace(socketPath)
	if socketPath == "" {
		return errors.New("memif socket path is required")
	}
	if err := m.stop(ctx, vnf.ID, false); err != nil {
		return err
	}
	m.CleanupLegacyNetwork(vnf.NetworkID)

	server, err := startMemifDHCPv4(ctx, memifDHCPv4Config{
		VNF:         vnf,
		Name:        vnfMemifName(vnf),
		SocketPath:  socketPath,
		InterfaceID: ifID,
		MAC:         vnfMemifDHCPMAC(vnf.ID),
		LeasePath:   m.leasePath(vnf.ID),
		Port:        m.port(),
	})
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.servers == nil {
		m.servers = make(map[int64]*managedVNF)
	}
	m.servers[vnf.ID] = &managedVNF{vnfType: vnf.Type, memif: server, done: make(chan struct{})}
	m.mu.Unlock()
	m.registerDHCPConfig(vnf)
	return nil
}

// StartShared starts a VNF on its network's shared memif. One gVisor stack is
// created per network and all userspace VNFs on that network register listeners
// on it; the memif itself is owned by the API (VPP master) and must already
// exist at socketPath.
func (m *VNFManager) StartShared(ctx context.Context, vnf store.VNF, socketPath string, ifID uint32, address, ipv6Address string) error {
	if vnf.ID < 1 {
		return errors.New("invalid VNF id")
	}
	if vnf.NetworkID < 1 {
		return errors.New("invalid network id")
	}
	if vnf.Type != store.VNFTypeDHCPv4 && vnf.Type != store.VNFTypeDNS {
		return fmt.Errorf("shared memif transport currently supports DHCPv4 and DNS, got %q", vnf.Type)
	}
	if strings.TrimSpace(socketPath) == "" {
		return errors.New("shared memif socket path is required")
	}
	if err := m.stop(ctx, vnf.ID, false); err != nil {
		return err
	}
	m.CleanupLegacyNetwork(vnf.NetworkID)

	m.mu.Lock()
	network := m.shared[vnf.NetworkID]
	m.mu.Unlock()
	if network != nil {
		if network.address != address {
			return fmt.Errorf("shared VNF memif for network %d already uses %s", vnf.NetworkID, network.address)
		}
		if err := network.ensureIPv6Address(ipv6Address); err != nil {
			return err
		}
	}
	if network == nil {
		created, err := startSharedNetwork(ctx, sharedNetworkConfig{
			NetworkID:   vnf.NetworkID,
			SocketPath:  socketPath,
			InterfaceID: ifID,
			Address:     address,
			IPv6Address: ipv6Address,
			MAC:         NetworkVNFStackMAC(vnf.NetworkID),
		})
		if err != nil {
			return err
		}
		m.mu.Lock()
		if existing := m.shared[vnf.NetworkID]; existing != nil {
			m.mu.Unlock()
			created.close()
			network = existing
		} else {
			m.shared[vnf.NetworkID] = created
			network = created
			m.mu.Unlock()
		}
	}

	var addErr error
	switch vnf.Type {
	case store.VNFTypeDHCPv4:
		addErr = network.addDHCPv4(vnf, m.leasePath(vnf.ID), m.port())
	case store.VNFTypeDNS:
		addErr = network.addDNS(vnf)
	default:
		addErr = fmt.Errorf("unsupported shared VNF type %q", vnf.Type)
	}
	if addErr != nil {
		if network.removeVNF(vnf.ID) {
			m.mu.Lock()
			if m.shared[vnf.NetworkID] == network {
				delete(m.shared, vnf.NetworkID)
			}
			m.mu.Unlock()
			network.close()
		}
		return addErr
	}

	m.mu.Lock()
	m.servers[vnf.ID] = &managedVNF{
		vnfType:   vnf.Type,
		shared:    network,
		networkID: vnf.NetworkID,
		done:      make(chan struct{}),
	}
	m.mu.Unlock()
	if vnf.Type == store.VNFTypeDNS {
		m.registerDNSRuntime(vnf.ID, network.dnsHandler())
	} else {
		m.registerDHCPConfig(vnf)
	}
	log.Info().
		Int64("vnf_id", vnf.ID).
		Int64("network_id", vnf.NetworkID).
		Str("socket", socketPath).
		Str("address", address).
		Msg("VNF started on shared memif")
	return nil
}

// Stop terminates the VNF server. Lease files are removed only when
// removeLeases is true (VNF deletion).
func (m *VNFManager) Stop(ctx context.Context, vnfID int64, removeLeases bool) error {
	return m.stop(ctx, vnfID, removeLeases)
}

// clearSharedNeighbors drops the shared VNF stack's cached IPv4-to-MAC
// mappings for a network. The DNS VNF runs on that stack, and a DHCPv4
// reservation can move an address to a different interface MAC.
func (m *VNFManager) clearSharedNeighbors(networkID int64) {
	if networkID < 1 {
		return
	}
	m.mu.Lock()
	network := m.shared[networkID]
	m.mu.Unlock()
	if network != nil {
		network.clearNeighbors()
	}
}

// Reload swaps a running runtime's type-specific configuration in place. The
// process, the CoreDHCP socket, the DNS listener, the lease file, and the GoBGP
// server all stay up; only the handler or advertised prefix set changes. It
// fails when the runtime is not running or the proposed config is invalid, and
// a failed reload leaves the previous configuration serving.
func (m *VNFManager) Reload(ctx context.Context, vnf store.VNF) error {
	if vnf.ID < 1 {
		return errors.New("invalid VNF id")
	}
	if !store.ValidVNFType(vnf.Type) {
		return fmt.Errorf("unsupported VNF type %q", vnf.Type)
	}
	m.mu.Lock()
	managed := m.servers[vnf.ID]
	m.mu.Unlock()
	if managed == nil {
		return fmt.Errorf("VNF %d is not running", vnf.ID)
	}
	if managed.vnfType != vnf.Type {
		return fmt.Errorf("VNF %d is a %s runtime, not %s", vnf.ID, managed.vnfType, vnf.Type)
	}

	switch vnf.Type {
	case store.VNFTypeDHCPv4:
		if managed.shared == nil && managed.memif == nil && managed.servers == nil {
			return fmt.Errorf("DHCPv4 VNF %d has no running server", vnf.ID)
		}
		if _, err := newDHCPv4Handlers(vnf, m.leasePath(vnf.ID), m.port()); err != nil {
			return err
		}
		m.registerDHCPConfig(vnf)
		// A reservation or option write can move an address to a new interface
		// MAC. The DNS VNF shares the network stack, so drop its cached client
		// MACs before the next guest boots.
		m.clearSharedNeighbors(vnf.NetworkID)
		return nil
	case store.VNFTypeDHCPv6:
		if managed.servers == nil {
			return fmt.Errorf("DHCPv6 VNF %d has no running server", vnf.ID)
		}
		hostIf := managed.hostIf
		if strings.TrimSpace(hostIf) == "" {
			hostIf = "memif"
		}
		if _, err := newDHCPv6Handlers(vnf, hostIf, m.leasePath(vnf.ID)); err != nil {
			return err
		}
		m.registerDHCPConfig(vnf)
		return nil
	case store.VNFTypeDNS:
		if managed.shared == nil {
			return fmt.Errorf("DNS VNF %d is not running on a shared network", vnf.ID)
		}
		if err := managed.shared.reloadDNS(vnf); err != nil {
			return err
		}
		m.registerDNSRuntime(vnf.ID, managed.shared.dnsHandler())
		return nil
	case store.VNFTypeBGP:
		if managed.bgp != nil {
			return managed.bgp.reload(ctx, vnf)
		}
		if managed.bgpMemif != nil && managed.bgpMemif.server != nil {
			return managed.bgpMemif.server.reload(ctx, vnf)
		}
		return fmt.Errorf("BGP VNF %d has no running server", vnf.ID)
	default:
		return fmt.Errorf("VNF %d type %q has no daemon runtime", vnf.ID, vnf.Type)
	}
}

// stop tears down the runtime behind vnfID, closing its shared network when it
// was the last user, its BGP, memif, or CoreDHCP server, and forgets the
// runtime's lease hooks. Lease files are removed only when removeLeases is set;
// it fails with ctx.Err() or a timeout when a server does not exit in time.
func (m *VNFManager) stop(ctx context.Context, vnfID int64, removeLeases bool) error {
	m.mu.Lock()
	managed := m.servers[vnfID]
	m.mu.Unlock()

	if managed != nil {
		if managed.shared != nil {
			empty := managed.shared.removeVNF(vnfID)
			if empty {
				m.mu.Lock()
				if m.shared[managed.networkID] == managed.shared {
					delete(m.shared, managed.networkID)
				}
				m.mu.Unlock()
				managed.shared.close()
			}
		} else if managed.bgp != nil {
			managed.bgp.Close(ctx)
		} else if managed.bgpMemif != nil {
			managed.bgpMemif.Close(ctx)
		} else if managed.memif != nil {
			managed.memif.Close()
		} else if managed.servers != nil {
			managed.servers.Close()
			select {
			case <-managed.done:
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(vnfStopTimeout):
				return errors.New("VNF server did not stop in time")
			}
		}

		m.mu.Lock()
		if m.servers[vnfID] == managed {
			delete(m.servers, vnfID)
		}
		m.mu.Unlock()
		m.unregisterVNF(vnfID, managed.vnfType)
	}
	unregisterLeaseRuntime(m.leasePath(vnfID))

	if removeLeases {
		_ = os.Remove(m.leasePath(vnfID))
	}
	return nil
}

// Running reports whether a VNF server is currently running.
func (m *VNFManager) Running(vnfID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.servers[vnfID]
	return ok
}

// Healthy reports whether the runtime behind a running VNF is still alive.
// CoreDHCP servers close their done channel when the server exits; other
// runtimes are considered healthy while they are in the manager's map.
func (m *VNFManager) Healthy(vnfID int64) bool {
	m.mu.Lock()
	managed := m.servers[vnfID]
	m.mu.Unlock()
	if managed == nil {
		return false
	}
	if managed.shared != nil {
		return !managed.shared.isClosed()
	}
	if managed.servers != nil {
		select {
		case <-managed.done:
			return false
		default:
		}
	}
	return true
}

// BGPStatus returns the session and RIB snapshot for a running BGP VNF. A
// VNF that is not running yields a status with Running=false; a running VNF
// of another type is an error.
func (m *VNFManager) BGPStatus(ctx context.Context, vnfID int64) (BGPStatus, error) {
	m.mu.Lock()
	managed := m.servers[vnfID]
	m.mu.Unlock()
	if managed == nil {
		return BGPStatus{}, nil
	}
	switch {
	case managed.bgp != nil:
		return managed.bgp.Status(ctx), nil
	case managed.bgpMemif != nil && managed.bgpMemif.server != nil:
		return managed.bgpMemif.server.Status(ctx), nil
	default:
		return BGPStatus{}, fmt.Errorf("VNF %d is not a BGP VNF", vnfID)
	}
}

// DNSRecords returns the dynamic DNS records currently registered for a DNS
// VNF. Static records live in the VNF configuration and are not included.
func (m *VNFManager) DNSRecords(vnfID int64) []DNSRecordView {
	m.dnsMu.Lock()
	handler := m.dnsRuntimes[vnfID]
	m.dnsMu.Unlock()
	if handler == nil {
		return []DNSRecordView{}
	}
	return handler.DynamicRecords()
}

// RemoveLeases drops individual leases from a DHCP VNF. Running runtimes are
// updated in memory and persisted; when the VNF is not running the lease file
// is edited directly so stale leases do not reappear on the next start. Dynamic
// DNS records reconcile from the lease files automatically.
func (m *VNFManager) RemoveLeases(_ context.Context, vnfID int64, clientIDs []string) (int, error) {
	if vnfID < 1 {
		return 0, errors.New("invalid VNF id")
	}
	ids := make([]string, 0, len(clientIDs))
	seen := make(map[string]struct{}, len(clientIDs))
	for _, clientID := range clientIDs {
		clientID = strings.TrimSpace(clientID)
		if clientID == "" {
			continue
		}
		if _, ok := seen[clientID]; ok {
			continue
		}
		seen[clientID] = struct{}{}
		ids = append(ids, clientID)
	}
	if len(ids) == 0 {
		return 0, nil
	}

	path := m.leasePath(vnfID)
	removed, live := removeRuntimeLeases(path, ids)
	if !live {
		var err error
		removed, err = removeLeasesFromFile(path, ids)
		if err != nil {
			return 0, err
		}
	}
	if removed > 0 {
		m.syncDNSRecords()
	}
	return removed, nil
}

// Leases returns the persisted leases for a VNF and marks whether they are active.
func (m *VNFManager) Leases(_ context.Context, vnfID int64) ([]store.VNFLease, error) {
	path := m.leasePath(vnfID)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return []store.VNFLease{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read VNF leases: %w", err)
	}

	var file leaseFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse VNF leases: %w", err)
	}
	now := time.Now()
	leases := make([]store.VNFLease, 0, len(file.Leases))
	for _, lease := range file.Leases {
		leases = append(leases, store.VNFLease{
			ClientID:  lease.ClientID,
			Address:   lease.Address,
			Hostname:  lease.Hostname,
			ExpiresAt: lease.Expires,
			Active:    lease.Expires.After(now),
		})
	}
	sort.Slice(leases, func(i, j int) bool {
		if leases[i].Address == leases[j].Address {
			return leases[i].ClientID < leases[j].ClientID
		}
		return leases[i].Address < leases[j].Address
	})
	return leases, nil
}

// CleanupLegacyNetwork removes DHCP runtime state left by the old
// per-network DHCP implementation.
func (m *VNFManager) CleanupLegacyNetwork(networkID int64) {
	if networkID < 1 {
		return
	}
	removeLegacyDHCP(m.LegacyDir, networkID)
	_ = os.Remove(filepath.Join(m.LegacyDir, strconv.FormatInt(networkID, 10)+".coredhcp.json"))
}

// ResetRuntime stops every DHCP server but keeps lease files. It is used when
// VPP restarts and the tap interfaces backing those servers disappear.
func (m *VNFManager) ResetRuntime(_ context.Context) error {
	return m.stopAll()
}

// Close stops all VNF servers but keeps lease files.
func (m *VNFManager) Close() error {
	err := m.stopAll()
	m.stopDNSSync()
	return err
}

// stopAll stops every managed VNF under one shared context and then closes any
// remaining shared networks, keeping lease files. Per-server failures are
// joined into a single error.
func (m *VNFManager) stopAll() error {
	m.mu.Lock()
	ids := make([]int64, 0, len(m.servers))
	for id := range m.servers {
		ids = append(ids, id)
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*vnfStopTimeout)
	defer cancel()

	var errs []error
	for _, id := range ids {
		if err := m.stop(ctx, id, false); err != nil {
			errs = append(errs, err)
		}
	}
	m.mu.Lock()
	remaining := make([]*sharedNetwork, 0, len(m.shared))
	for id, network := range m.shared {
		remaining = append(remaining, network)
		delete(m.shared, id)
	}
	m.mu.Unlock()
	for _, network := range remaining {
		network.close()
	}
	return errors.Join(errs...)
}

// port returns the configured DHCP port, falling back to defaultDHCPPort when
// Port is unset or non-positive.
func (m *VNFManager) port() int {
	if m.Port > 0 {
		return m.Port
	}
	return defaultDHCPPort
}

// leasePath returns the JSON lease file path for a VNF, under the manager's
// directory and named by VNF ID.
func (m *VNFManager) leasePath(vnfID int64) string {
	return filepath.Join(m.Dir, strconv.FormatInt(vnfID, 10)+".json")
}

// buildDHCPv4Config validates the VNF's gateway, range, DNS, lease time, static
// assignments, and options and assembles the CoreDHCP v4 config listening on
// hostIf. It rejects a range outside the gateway subnet, any range including
// the network, broadcast, or gateway address, and ranges above maxDHCPRangeSize.
func buildDHCPv4Config(vnf store.VNF, hostIf, leasePath string, port int) (*coredhcpconfig.Config, error) {
	if port <= 0 {
		port = defaultDHCPPort
	}
	gateway, ipnet, err := net.ParseCIDR(strings.TrimSpace(vnf.Config.Gateway))
	if err != nil {
		return nil, fmt.Errorf("parse DHCPv4 gateway %q: %w", vnf.Config.Gateway, err)
	}
	gateway4 := gateway.To4()
	network4 := ipnet.IP.To4()
	if gateway4 == nil || network4 == nil {
		return nil, errors.New("DHCPv4 gateway must be an IPv4 CIDR")
	}
	ones, bits := ipnet.Mask.Size()
	if bits != 32 || ones > 30 {
		return nil, errors.New("DHCPv4 gateway prefix must be /30 or smaller")
	}
	broadcast := broadcastIPv4(ipnet)
	if gateway4.Equal(network4) || gateway4.Equal(broadcast) {
		return nil, errors.New("DHCPv4 gateway must be a usable host address")
	}

	start4 := net.ParseIP(strings.TrimSpace(vnf.Config.RangeStart)).To4()
	end4 := net.ParseIP(strings.TrimSpace(vnf.Config.RangeEnd)).To4()
	if start4 == nil || end4 == nil {
		return nil, errors.New("DHCPv4 range must contain valid IPv4 addresses")
	}
	for _, addr := range []net.IP{start4, end4} {
		if !ipnet.Contains(addr) {
			return nil, errors.New("DHCPv4 range must be inside the gateway subnet")
		}
		if addr.Equal(network4) || addr.Equal(broadcast) {
			return nil, errors.New("DHCPv4 range cannot include the network or broadcast address")
		}
		if addr.Equal(gateway4) {
			return nil, errors.New("DHCPv4 range cannot include the gateway address")
		}
	}
	if bytesCompare(start4, end4) > 0 {
		return nil, errors.New("DHCPv4 range start must not be after range end")
	}
	if bytesCompare(start4, gateway4) <= 0 && bytesCompare(end4, gateway4) >= 0 {
		return nil, errors.New("DHCPv4 range cannot include the gateway address")
	}
	rangeSize := uint64(binary.BigEndian.Uint32(end4)) - uint64(binary.BigEndian.Uint32(start4)) + 1
	if rangeSize > maxDHCPRangeSize {
		return nil, fmt.Errorf("DHCPv4 range must contain at most %d addresses", maxDHCPRangeSize)
	}
	dns, err := normalizeDNS(vnf.Config.DNS, false)
	if err != nil {
		return nil, err
	}
	leaseTime, err := vnfLeaseTime(vnf.Config.LeaseTime)
	if err != nil {
		return nil, err
	}
	staticArg := ""
	if len(vnf.Config.StaticAssignments) > 0 {
		data, err := json.Marshal(vnf.Config.StaticAssignments)
		if err != nil {
			return nil, fmt.Errorf("encode DHCP static assignments: %w", err)
		}
		staticArg = string(data)
	}
	optionsArg := ""
	if len(vnf.Config.DHCPOptions) > 0 {
		data, err := json.Marshal(vnf.Config.DHCPOptions)
		if err != nil {
			return nil, fmt.Errorf("encode DHCP options: %w", err)
		}
		optionsArg = string(data)
	}

	// The lease path is the registry key of the live handler, so a reload can
	// swap the handler while the CoreDHCP listener keeps its socket.
	args := []string{
		leasePath,
		gateway4.String(),
		net.IP(ipnet.Mask).String(),
		start4.String(),
		end4.String(),
		strings.Join(dns, ","),
		leasePath,
		leaseTime.String(),
		broadcast.String(),
		dhcpServerIP(vnf.Config).String(),
		staticArg,
		optionsArg,
	}
	return &coredhcpconfig.Config{
		Server4: &coredhcpconfig.ServerConfig{
			Addresses: []net.UDPAddr{{
				IP:   net.IPv4zero,
				Port: port,
				Zone: hostIf,
			}},
			Plugins: []coredhcpconfig.PluginConfig{{
				Name: coreDHCPv4LivePlugin,
				Args: args,
			}},
		},
	}, nil
}

// buildDHCPv6Config validates the VNF's IPv6 gateway prefix, range, DNS, lease
// time, and options and assembles the CoreDHCP v6 config using the VNF-derived
// server DUID. It rejects non-IPv6 values, ranges outside the prefix or
// covering the gateway or subnet-router anycast address, and oversized ranges.
func buildDHCPv6Config(vnf store.VNF, hostIf, leasePath string) (*coredhcpconfig.Config, error) {
	gatewayCIDR := strings.TrimSpace(vnf.Config.Gateway)
	prefix, err := netip.ParsePrefix(gatewayCIDR)
	if err != nil {
		return nil, fmt.Errorf("parse DHCPv6 gateway %q: %w", gatewayCIDR, err)
	}
	if !prefix.Addr().Is6() {
		return nil, errors.New("DHCPv6 gateway must be an IPv6 CIDR")
	}
	if prefix.Bits() > 128 {
		return nil, errors.New("DHCPv6 prefix is invalid")
	}
	gateway := prefix.Addr()
	if gateway.IsUnspecified() {
		return nil, errors.New("DHCPv6 gateway must be a usable address")
	}
	start, err := netip.ParseAddr(strings.TrimSpace(vnf.Config.RangeStart))
	if err != nil || !start.Is6() {
		return nil, errors.New("DHCPv6 range start must be a valid IPv6 address")
	}
	end, err := netip.ParseAddr(strings.TrimSpace(vnf.Config.RangeEnd))
	if err != nil || !end.Is6() {
		return nil, errors.New("DHCPv6 range end must be a valid IPv6 address")
	}
	if !prefix.Contains(start) || !prefix.Contains(end) {
		return nil, errors.New("DHCPv6 range must be inside the gateway prefix")
	}
	if start.Compare(end) > 0 {
		return nil, errors.New("DHCPv6 range start must not be after range end")
	}
	if start.Compare(gateway) <= 0 && end.Compare(gateway) >= 0 {
		return nil, errors.New("DHCPv6 range cannot include the gateway address")
	}
	anycast := prefix.Masked().Addr()
	if start.Compare(anycast) <= 0 && end.Compare(anycast) >= 0 {
		return nil, errors.New("DHCPv6 range cannot include the subnet-router anycast address")
	}
	if !v6RangeWithinLimit(start, end) {
		return nil, fmt.Errorf("DHCPv6 range must contain at most %d addresses", maxDHCPRangeSize)
	}
	dns, err := normalizeDNS(vnf.Config.DNS, true)
	if err != nil {
		return nil, err
	}
	leaseTime, err := vnfLeaseTime(vnf.Config.LeaseTime)
	if err != nil {
		return nil, err
	}
	duidMAC := vnfDUIDMAC(vnf.ID)
	optionsArg := ""
	if len(vnf.Config.DHCPOptions) > 0 {
		data, err := json.Marshal(vnf.Config.DHCPOptions)
		if err != nil {
			return nil, fmt.Errorf("encode DHCP options: %w", err)
		}
		optionsArg = string(data)
	}

	// The lease path is the registry key of the live handler, so a reload can
	// swap the handler while the CoreDHCP listener keeps its socket.
	args := []string{
		leasePath,
		gatewayCIDR,
		start.String(),
		end.String(),
		strings.Join(dns, ","),
		leasePath,
		leaseTime.String(),
		duidMAC.String(),
		optionsArg,
	}
	return &coredhcpconfig.Config{
		Server6: &coredhcpconfig.ServerConfig{
			Addresses: []net.UDPAddr{{
				IP:   dhcpv6.AllDHCPRelayAgentsAndServers,
				Port: coreDHCPv6Port,
				Zone: hostIf,
			}},
			Plugins: []coredhcpconfig.PluginConfig{{
				Name: coreDHCPv6LivePlugin,
				Args: args,
			}},
		},
	}, nil
}

// dhcpServerIP returns the IPv4 server address from BindIP, falling back to the
// gateway when BindIP is blank or not IPv4, and nil when neither parses as an
// IPv4 CIDR.
func dhcpServerIP(cfg store.VNFConfig) net.IP {
	if strings.TrimSpace(cfg.BindIP) != "" {
		if ip, _, err := net.ParseCIDR(strings.TrimSpace(cfg.BindIP)); err == nil {
			if ip4 := ip.To4(); ip4 != nil {
				return ip4
			}
		}
	}
	if ip, _, err := net.ParseCIDR(strings.TrimSpace(cfg.Gateway)); err == nil {
		return ip.To4()
	}
	return nil
}

// vnfLeaseTime parses the configured lease duration, returning coreDHCPLeaseTime
// when the value is blank and an error when it is unparsable or non-positive.
// It accepts standard durations and the legacy compact forms through
// DecodeLeaseTime.
func vnfLeaseTime(value string) (time.Duration, error) {
	if strings.TrimSpace(value) == "" {
		return coreDHCPLeaseTime, nil
	}
	return DecodeLeaseTime(value)
}

// normalizeDNS splits a comma-separated resolver list, trimming blanks, and
// returns canonical addresses; it rejects entries that are not IPv4, or not
// IPv6 when ipv6 is set. A blank value yields nil.
func normalizeDNS(value string, ipv6 bool) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		ip := net.ParseIP(part)
		if ip == nil {
			return nil, fmt.Errorf("invalid DNS address %q", part)
		}
		if ipv6 {
			if ip.To4() != nil {
				return nil, fmt.Errorf("DNS address %q is not IPv6", part)
			}
			out = append(out, ip.To16().String())
		} else {
			if ip.To4() == nil {
				return nil, fmt.Errorf("DNS address %q is not IPv4", part)
			}
			out = append(out, ip.To4().String())
		}
	}
	return out, nil
}

// v6RangeWithinLimit reports whether the inclusive IPv6 range from start to end
// holds at most maxDHCPRangeSize addresses, computed with big integers so the
// check cannot overflow.
func v6RangeWithinLimit(start, end netip.Addr) bool {
	startInt := new(big.Int).SetBytes(start.AsSlice())
	endInt := new(big.Int).SetBytes(end.AsSlice())
	size := new(big.Int).Sub(endInt, startInt)
	size.Add(size, big.NewInt(1))
	return size.Cmp(big.NewInt(maxDHCPRangeSize)) <= 0
}

// vnfDUIDMAC returns the 02:4e:56:46:xx:xx DUID-LL MAC for a VNF, built from
// the low 16 bits of its ID.
func vnfDUIDMAC(vnfID int64) net.HardwareAddr {
	return net.HardwareAddr{
		0x02, 0x4e, 0x56, 0x46,
		byte(uint64(vnfID) >> 8), byte(vnfID),
	}
}

// vnfMemifMAC returns the 02:4d:4d:xx:xx:xx MAC for the VPP side of a VNF memif,
// built from the low 24 bits of the VNF ID.
func vnfMemifMAC(vnfID int64) net.HardwareAddr {
	return net.HardwareAddr{
		0x02, 0x4d, 0x4d,
		byte(uint64(vnfID) >> 16), byte(uint64(vnfID) >> 8), byte(vnfID),
	}
}

// vnfMemifDHCPMAC returns the 02:4e:4d:xx:xx:xx MAC for the gVisor side of a
// DHCPv4 memif VNF, built from the low 24 bits of the VNF ID.
func vnfMemifDHCPMAC(vnfID int64) net.HardwareAddr {
	return net.HardwareAddr{
		0x02, 0x4e, 0x4d,
		byte(uint64(vnfID) >> 16), byte(uint64(vnfID) >> 8), byte(vnfID),
	}
}

// vnfMemifBGPMAC is the gVisor-side MAC for BGP memif VNFs. It must differ
// from vnfMemifMAC (which belongs to the VPP memif master port); reusing the
// master's MAC makes the two ends of the link claim the same address and
// breaks L2 learning/forwarding on the bridge domain.
func vnfMemifBGPMAC(vnfID int64) net.HardwareAddr {
	return net.HardwareAddr{
		0x02, 0x4f, 0x4d,
		byte(uint64(vnfID) >> 16), byte(uint64(vnfID) >> 8), byte(vnfID),
	}
}

// vnfMemifName returns the VNF's trimmed name, or a vnf<ID> fallback when the
// name is empty.
func vnfMemifName(vnf store.VNF) string {
	if name := strings.TrimSpace(vnf.Name); name != "" {
		return name
	}
	return fmt.Sprintf("vnf%d", vnf.ID)
}

// VNFMemifMAC returns the locally administered MAC used by the API side of a
// VNF's memif interface.
func VNFMemifMAC(vnfID int64) net.HardwareAddr {
	return vnfMemifMAC(vnfID)
}

// broadcastIPv4 returns the directed broadcast address for ipnet by OR-ing the
// host bits of the mask into the network address.
func broadcastIPv4(ipnet *net.IPNet) net.IP {
	ip := ipnet.IP.To4()
	out := make(net.IP, net.IPv4len)
	for i := 0; i < 4; i++ {
		out[i] = ip[i] | ^ipnet.Mask[i]
	}
	return out
}

// waitForLink polls ip link show every 50ms until hostIf exists or timeout
// elapses, honoring ctx cancellation. It fails immediately when the ip command
// is not installed and with a timeout error when the link never appears.
func waitForLink(ctx context.Context, hostIf string, timeout time.Duration) error {
	if _, err := exec.LookPath("ip"); err != nil {
		return fmt.Errorf("ip command is not available: %w", err)
	}
	deadline := time.Now().Add(timeout)
	for {
		if _, err := runIP(ctx, "link", "show", "dev", hostIf); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("tap interface %s did not appear", hostIf)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// runIP runs the ip command with args and returns its trimmed combined output;
// the command's exit status is returned for callers that only need success.
func runIP(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// removeLegacyDHCP terminates a dnsmasq instance left by an older server
// version and removes its pid/config/lease files.
func removeLegacyDHCP(dir string, networkID int64) {
	base := filepath.Join(dir, strconv.FormatInt(networkID, 10))
	pidPath := base + ".pid"
	configPath := base + ".conf"

	if pid, ok := readPIDFile(pidPath); ok && processIsLegacyDNSMasq(pid, configPath) {
		_ = syscall.Kill(pid, syscall.SIGTERM)
		deadline := time.Now().Add(vnfStopTimeout)
		for time.Now().Before(deadline) && processExists(pid) && processIsLegacyDNSMasq(pid, configPath) {
			time.Sleep(50 * time.Millisecond)
		}
		if processExists(pid) && processIsLegacyDNSMasq(pid, configPath) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}

	for _, path := range []string{configPath, pidPath, base + ".leases"} {
		_ = os.Remove(path)
	}
}

// readPIDFile reads a positive PID from path, reporting false when the file is
// missing, unparsable, or does not hold a positive integer.
func readPIDFile(path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		return 0, false
	}
	return pid, true
}

// processExists reports whether pid names a live process, counting EPERM as
// alive because the process exists but is owned by another user.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// processIsLegacyDNSMasq reports whether pid is a dnsmasq process whose command
// line references configPath, preventing cleanup from signalling an unrelated
// process that reused the PID.
func processIsLegacyDNSMasq(pid int, configPath string) bool {
	comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err != nil || strings.TrimSpace(string(comm)) != "dnsmasq" {
		return false
	}
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	return strings.Contains(string(cmdline), configPath)
}
