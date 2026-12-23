package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/coredhcp/coredhcp/handler"
	"github.com/insomniacslk/dhcp/dhcpv4"
	"github.com/rs/zerolog/log"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv6"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/voidstarit/rookery/internal/store"
)

// sharedNetwork is one gVisor netstack connected to a network's shared VPP
// memif. All userspace VNFs on that network (DHCPv4 and later BGP) register
// listeners on this stack instead of creating a memif per VNF.
type sharedNetwork struct {
	networkID   int64
	address     string
	ipv6Address string
	socket      string
	ifID        uint32
	mac         net.HardwareAddr

	stack  *stack.Stack
	link   *channel.Endpoint
	memif  *memifLink
	cancel context.CancelFunc
	done   chan struct{}

	mu    sync.Mutex
	vnfs  map[int64]string
	dhcp4 *sharedDHCPv4
	dns   *sharedDNS

	closeOnce sync.Once
	closed    bool
}

type sharedNetworkConfig struct {
	NetworkID   int64
	SocketPath  string
	InterfaceID uint32
	Address     string // IPv4 service CIDR, normally .2/prefix
	IPv6Address string // IPv6 service CIDR, normally .2/prefix
	MAC         net.HardwareAddr
}

type sharedDHCPv4 struct {
	vnfID    int64
	conn     *gonet.UDPConn
	handlers []handler.Handler4
	cancel   context.CancelFunc
	done     chan struct{}
}

// NetworkVNFMemifID is the memif interface/socket id for a network's shared
// VNF memif. The high bit keeps it distinct from per-VNF memif ids.
func NetworkVNFMemifID(networkID int64) uint32 {
	return 0x80000000 | uint32(networkID)
}

// NetworkVNFMemifMAC is the VPP master MAC for a network's shared VNF memif.
func NetworkVNFMemifMAC(networkID int64) net.HardwareAddr {
	return net.HardwareAddr{0x02, 0x4d, 0x4e, byte(uint64(networkID) >> 16), byte(uint64(networkID) >> 8), byte(networkID)}
}

// NetworkVNFStackMAC is the gVisor slave MAC for a network's shared VNF memif.
func NetworkVNFStackMAC(networkID int64) net.HardwareAddr {
	return net.HardwareAddr{0x02, 0x4e, 0x4e, byte(uint64(networkID) >> 16), byte(uint64(networkID) >> 8), byte(networkID)}
}

// startSharedNetwork builds the shared userspace VNF stack for a network:
// validates the service addresses and MAC, creates a gVisor netstack with
// routes to the BVI, and connects a memif slave. Partial stacks are closed on
// error.
func startSharedNetwork(ctx context.Context, cfg sharedNetworkConfig) (*sharedNetwork, error) {
	if cfg.NetworkID < 1 {
		return nil, errors.New("invalid network id")
	}
	if cfg.SocketPath == "" {
		return nil, errors.New("shared memif socket path is required")
	}
	if len(cfg.MAC) != 6 {
		return nil, errors.New("shared memif MAC must contain 6 bytes")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ip, ipnet, err := net.ParseCIDR(cfg.Address)
	if err != nil || ip.To4() == nil {
		return nil, fmt.Errorf("parse shared VNF address %q: %w", cfg.Address, err)
	}
	ones, bits := ipnet.Mask.Size()
	if bits != 32 {
		return nil, fmt.Errorf("shared VNF address %q is not IPv4", cfg.Address)
	}
	var ipv6Addr net.IP
	ipv6Prefix := 0
	if strings.TrimSpace(cfg.IPv6Address) != "" {
		parsed, parsedNet, err := net.ParseCIDR(strings.TrimSpace(cfg.IPv6Address))
		if err != nil || parsed.To4() != nil {
			return nil, fmt.Errorf("parse shared IPv6 VNF address %q: %w", cfg.IPv6Address, err)
		}
		ipv6Addr = parsed.To16()
		ipv6Prefix, _ = parsedNet.Mask.Size()
	}

	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol, ipv6.NewProtocol, arp.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{udp.NewProtocol, tcp.NewProtocol},
	})
	link := channel.New(memifDHCPRingSize, memifDHCPMTU, tcpip.LinkAddress(cfg.MAC))
	eth := ethernet.New(link)
	if err := s.CreateNIC(1, eth); err != nil {
		return nil, fmt.Errorf("create shared netstack NIC: %v", err)
	}
	if err := s.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          header.IPv4ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFromSlice(ip.To4()), PrefixLen: ones},
	}, stack.AddressProperties{}); err != nil {
		return nil, fmt.Errorf("assign shared netstack address %s: %v", ip, err)
	}
	// VPP owns the bridge-domain gateway at the first host address (normally
	// .1). The userspace stack must use it for off-subnet traffic so DNS
	// replies to routed/external clients do not try to ARP the client on the
	// memif segment.
	gateway := firstIPv4Host(ipnet)
	routes := []tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}}
	if gateway != nil && !gateway.Equal(ip) {
		routes[0].Gateway = tcpip.AddrFromSlice(gateway)
	}
	if ipv6Addr != nil {
		if err := s.AddProtocolAddress(1, tcpip.ProtocolAddress{
			Protocol:          header.IPv6ProtocolNumber,
			AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFromSlice(ipv6Addr), PrefixLen: ipv6Prefix},
		}, stack.AddressProperties{}); err != nil {
			return nil, fmt.Errorf("assign shared IPv6 netstack address %s: %v", cfg.IPv6Address, err)
		}
		routes = append(routes, tcpip.Route{Destination: header.IPv6EmptySubnet, NIC: 1})
	}
	s.SetRouteTable(routes)

	memif, err := newMemifLink(cfg.SocketPath, cfg.InterfaceID, fmt.Sprintf("net%d-vnf", cfg.NetworkID), cfg.MAC)
	if err != nil {
		s.Close()
		s.Wait()
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	n := &sharedNetwork{
		networkID:   cfg.NetworkID,
		address:     cfg.Address,
		ipv6Address: cfg.IPv6Address,
		socket:      cfg.SocketPath,
		ifID:        cfg.InterfaceID,
		mac:         cfg.MAC,
		stack:       s,
		link:        link,
		memif:       memif,
		cancel:      cancel,
		done:        make(chan struct{}),
		vnfs:        make(map[int64]string),
	}
	go n.pumpRX(runCtx)
	go n.pumpTX(runCtx)
	return n, nil
}

// firstIPv4Host returns the first host address in an IPv4 network. Rookery
// uses it as the network BVI gateway for the shared VNF stack.
func firstIPv4Host(network *net.IPNet) net.IP {
	if network == nil {
		return nil
	}
	base := network.IP.To4()
	if base == nil {
		return nil
	}
	ones, bits := network.Mask.Size()
	if bits != 32 || ones > 30 {
		return nil
	}
	gateway := append(net.IP(nil), base...)
	for i := len(gateway) - 1; i >= 0; i-- {
		gateway[i]++
		if gateway[i] != 0 {
			break
		}
	}
	return gateway
}

// addDHCPv4 loads the DHCPv4 handler chain, binds a broadcast UDP endpoint on
// port, and registers the component for vnf. It fails when another DHCPv4 VNF
// is already registered on the network, in which case the new endpoint is
// closed and not installed.
func (n *sharedNetwork) addDHCPv4(vnf store.VNF, leasePath string, port int) error {
	if port <= 0 {
		port = defaultDHCPPort
	}
	handlers, err := newDHCPv4Handlers(vnf, leasePath, port)
	if err != nil {
		return err
	}

	var wq waiter.Queue
	endpoint, tcpipErr := n.stack.NewEndpoint(udp.ProtocolNumber, header.IPv4ProtocolNumber, &wq)
	if tcpipErr != nil {
		return fmt.Errorf("create shared DHCPv4 endpoint: %v", tcpipErr)
	}
	endpoint.SocketOptions().SetBroadcast(true)
	if err := endpoint.Bind(tcpip.FullAddress{NIC: 1, Port: uint16(port)}); err != nil {
		endpoint.Close()
		return fmt.Errorf("bind shared DHCPv4 endpoint: %v", err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	component := &sharedDHCPv4{
		vnfID:    vnf.ID,
		conn:     gonet.NewUDPConn(&wq, endpoint),
		handlers: handlers,
		cancel:   cancel,
		done:     make(chan struct{}),
	}

	n.mu.Lock()
	if n.dhcp4 != nil {
		n.mu.Unlock()
		component.cancel()
		_ = component.conn.Close()
		return errors.New("a DHCPv4 VNF is already registered on this network")
	}
	n.dhcp4 = component
	n.vnfs[vnf.ID] = vnf.Type
	n.mu.Unlock()

	go n.serveDHCPv4(runCtx, component)

	log.Info().
		Int64("vnf_id", vnf.ID).
		Int64("network_id", n.networkID).
		Str("address", n.address).
		Str("socket", n.socket).
		Str("leases", leasePath).
		Msg("DHCPv4 started on shared VNF memif")
	return nil
}

// serveDHCPv4 reads requests for one registered DHCPv4 component, writes the
// replies, and closes component.done on exit. Read errors end the loop, either
// silently during shutdown or with a warning log.
func (n *sharedNetwork) serveDHCPv4(ctx context.Context, component *sharedDHCPv4) {
	defer close(component.done)
	buf := make([]byte, 64*1024)
	for {
		read, _, err := component.conn.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			log.Warn().Int64("vnf_id", component.vnfID).Err(err).Msg("shared DHCPv4 read failed")
			return
		}
		reply, dst := replyDHCPv4(component.vnfID, component.handlers, buf[:read])
		if reply == nil || dst == nil {
			continue
		}
		if _, err := component.conn.WriteTo(reply.ToBytes(), dst); err != nil {
			log.Warn().Int64("vnf_id", component.vnfID).Stringer("dst", dst).Err(err).Msg("shared DHCPv4 write failed")
			continue
		}
		n.clearNeighborsAfterACK(reply)
	}
}

// clearNeighborsAfterACK drops the shared stack's cached client MACs once a
// DHCPv4 client commits to a lease. A client can reuse an address with a
// different interface MAC, for example after a Terraform replace recreates its
// interface. The DNS VNF shares this stack, so a stale IP-to-MAC entry makes
// its unicast replies follow the previous MAC until the entry expires.
func (n *sharedNetwork) clearNeighborsAfterACK(reply *dhcpv4.DHCPv4) {
	if n == nil || reply == nil || reply.MessageType() != dhcpv4.MessageTypeAck {
		return
	}
	n.clearNeighbors()
}

// clearNeighbors removes every cached IPv4-to-MAC mapping from the shared
// stack so the next outbound packet resolves the current MAC with ARP.
func (n *sharedNetwork) clearNeighbors() {
	if n == nil || n.stack == nil {
		return
	}
	if err := n.stack.ClearNeighbors(1, header.IPv4ProtocolNumber); err != nil {
		log.Warn().
			Int64("network_id", n.networkID).
			Str("error", err.String()).
			Msg("could not clear shared VNF neighbor cache")
	}
}

// replyDHCPv4 parses a DHCPv4 request, runs the handler chain for vnfID, and
// returns the response plus the UDP destination implied by the request's
// addressing. It returns nil, nil for non-request packets, unsupported message
// types, or when a handler drops the packet.
func replyDHCPv4(vnfID int64, handlers []handler.Handler4, payload []byte) (*dhcpv4.DHCPv4, *net.UDPAddr) {
	req, err := dhcpv4.FromBytes(payload)
	if err != nil || req.OpCode != dhcpv4.OpcodeBootRequest {
		return nil, nil
	}
	resp, err := dhcpv4.NewReplyFromRequest(req)
	if err != nil {
		return nil, nil
	}
	switch mt := req.MessageType(); mt {
	case dhcpv4.MessageTypeDiscover:
		resp.UpdateOption(dhcpv4.OptMessageType(dhcpv4.MessageTypeOffer))
	case dhcpv4.MessageTypeRequest:
		resp.UpdateOption(dhcpv4.OptMessageType(dhcpv4.MessageTypeAck))
	case dhcpv4.MessageTypeRelease:
	case dhcpv4.MessageTypeInform:
		resp.UpdateOption(dhcpv4.OptMessageType(dhcpv4.MessageTypeAck))
	default:
		return nil, nil
	}

	var stop bool
	for _, h := range handlers {
		resp, stop = h(req, resp)
		if stop {
			break
		}
	}
	if resp == nil {
		return nil, nil
	}
	log.Trace().
		Int64("vnf_id", vnfID).
		Str("client_id", req.ClientHWAddr.String()).
		Str("request", req.MessageType().String()).
		Str("reply", resp.MessageType().String()).
		Str("address", resp.YourIPAddr.String()).
		Int("option_count", len(resp.Options)).
		Str("options", resp.Options.String()).
		Msg("shared DHCPv4 reply prepared")

	switch {
	case !req.GatewayIPAddr.IsUnspecified():
		return resp, &net.UDPAddr{IP: req.GatewayIPAddr, Port: dhcpv4.ServerPort}
	case resp.MessageType() == dhcpv4.MessageTypeNak:
		return resp, &net.UDPAddr{IP: net.IPv4bcast, Port: dhcpv4.ClientPort}
	case !req.ClientIPAddr.IsUnspecified():
		return resp, &net.UDPAddr{IP: req.ClientIPAddr, Port: dhcpv4.ClientPort}
	case req.IsBroadcast():
		return resp, &net.UDPAddr{IP: net.IPv4bcast, Port: dhcpv4.ClientPort}
	default:
		return resp, &net.UDPAddr{IP: resp.YourIPAddr, Port: dhcpv4.ClientPort}
	}
}

// removeVNF unregisters vnfID and stops its DHCPv4 or DNS component, waiting up
// to vnfStopTimeout for DHCP shutdown. It reports whether the shared network now
// has no VNFs left.
func (n *sharedNetwork) removeVNF(vnfID int64) bool {
	n.mu.Lock()
	_, exists := n.vnfs[vnfID]
	if exists {
		delete(n.vnfs, vnfID)
	}
	if n.dhcp4 != nil && n.dhcp4.vnfID == vnfID {
		component := n.dhcp4
		n.dhcp4 = nil
		n.mu.Unlock()
		component.cancel()
		_ = component.conn.Close()
		select {
		case <-component.done:
		case <-time.After(vnfStopTimeout):
		}
		n.mu.Lock()
	}
	if n.dns != nil && n.dns.vnfID == vnfID {
		component := n.dns
		n.dns = nil
		n.mu.Unlock()
		component.close()
		n.mu.Lock()
	}
	empty := len(n.vnfs) == 0
	n.mu.Unlock()
	return empty
}

// pumpRX reads frames from the shared memif and injects them into the netstack
// as inbound IPv4, retrying after 100ms on transient errors. It returns when
// the context is canceled or the memif closes.
func (n *sharedNetwork) pumpRX(ctx context.Context) {
	for {
		frame, err := n.memif.readFrame(ctx)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, errMemifClosed) {
				return
			}
			log.Warn().Int64("network_id", n.networkID).Err(err).Msg("shared memif receive failed")
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(frame)})
		n.link.InjectInbound(header.IPv4ProtocolNumber, pkt)
	}
}

// pumpTX forwards packets produced by the shared netstack to the memif,
// retrying after 100ms on transient write errors. It returns when the context
// is canceled or the memif closes.
func (n *sharedNetwork) pumpTX(ctx context.Context) {
	for {
		pkt := n.link.ReadContext(ctx)
		if pkt == nil {
			return
		}
		view := pkt.ToView()
		err := n.memif.writeFrame(view.AsSlice())
		pkt.DecRef()
		if err == nil {
			continue
		}
		if ctx.Err() != nil || errors.Is(err, errMemifClosed) {
			return
		}
		log.Warn().Int64("network_id", n.networkID).Err(err).Msg("shared memif transmit failed")
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// close tears down the shared network once: it marks it closed, cancels the
// pumps, stops the DHCP and DNS components, closes the memif and netstack, and
// closes done.
func (n *sharedNetwork) close() {
	n.closeOnce.Do(func() {
		n.mu.Lock()
		n.closed = true
		n.mu.Unlock()
		if n.cancel != nil {
			n.cancel()
		}
		n.mu.Lock()
		component := n.dhcp4
		n.dhcp4 = nil
		dnsComponent := n.dns
		n.dns = nil
		n.mu.Unlock()
		if component != nil {
			component.cancel()
			_ = component.conn.Close()
			select {
			case <-component.done:
			case <-time.After(vnfStopTimeout):
			}
		}
		if dnsComponent != nil {
			dnsComponent.close()
		}
		if n.memif != nil {
			n.memif.close()
		}
		if n.link != nil {
			n.link.Close()
		}
		close(n.done)
		if n.stack != nil {
			n.stack.Close()
			n.stack.Wait()
		}
	})
}

// ensureIPv6Address adds the network's IPv6 service address to an existing
// shared stack. Older daemons created stacks without an IPv6 address; an API
// upgrade can add it without discarding the running DHCP/DNS VNFs.
func (n *sharedNetwork) ensureIPv6Address(cidr string) error {
	cidr = strings.TrimSpace(cidr)
	if cidr == "" {
		return nil
	}
	parsed, parsedNet, err := net.ParseCIDR(cidr)
	if err != nil || parsed.To4() != nil {
		return fmt.Errorf("parse shared IPv6 VNF address %q: %w", cidr, err)
	}
	prefix, _ := parsedNet.Mask.Size()

	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ipv6Address == cidr {
		return nil
	}
	if n.ipv6Address != "" {
		return fmt.Errorf("shared VNF memif for network %d already uses IPv6 %s", n.networkID, n.ipv6Address)
	}
	if err := n.stack.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          header.IPv6ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFromSlice(parsed.To16()), PrefixLen: prefix},
	}, stack.AddressProperties{}); err != nil {
		return fmt.Errorf("assign shared IPv6 netstack address %s: %v", cidr, err)
	}
	n.stack.SetRouteTable([]tcpip.Route{
		{Destination: header.IPv4EmptySubnet, NIC: 1},
		{Destination: header.IPv6EmptySubnet, NIC: 1},
	})
	n.ipv6Address = cidr
	log.Info().Int64("network_id", n.networkID).Str("ipv6_address", cidr).Msg("added IPv6 service address to shared VNF stack")
	return nil
}

// dnsHandler returns the DNS handler registered by the current DNS VNF, or nil
// when no DNS VNF is present.
func (n *sharedNetwork) dnsHandler() *dnsHandler {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.dns == nil {
		return nil
	}
	return n.dns.current()
}

// isClosed reports whether close has run on the shared network.
func (n *sharedNetwork) isClosed() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.closed
}
