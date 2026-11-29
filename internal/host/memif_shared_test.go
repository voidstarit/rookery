package host

import (
	"net"
	"testing"

	"github.com/insomniacslk/dhcp/dhcpv4"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/link/ethernet"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
)

func TestFirstIPv4Host(t *testing.T) {
	_, network, err := net.ParseCIDR("10.100.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	if got := firstIPv4Host(network); got == nil || got.String() != "10.100.0.1" {
		t.Fatalf("gateway = %v, want 10.100.0.1", got)
	}
	_, network, _ = net.ParseCIDR("192.168.88.0/24")
	if got := firstIPv4Host(network); got == nil || got.String() != "192.168.88.1" {
		t.Fatalf("gateway = %v, want 192.168.88.1", got)
	}
	if got := firstIPv4Host(nil); got != nil {
		t.Fatalf("nil network gateway = %v", got)
	}
}

// newNeighborStack builds a minimal gVisor stack with one IPv4 client MAC
// cached so neighbor-cache clearing can be asserted.
func newNeighborStack(t *testing.T) *stack.Stack {
	t.Helper()
	s := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
	})
	link := ethernet.New(channel.New(1, 1500, tcpip.LinkAddress("\x02\x00\x00\x00\x00\x01")))
	if err := s.CreateNIC(1, link); err != nil {
		t.Fatalf("create NIC: %v", err)
	}
	if err := s.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol: header.IPv4ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{
			Address:   tcpip.AddrFrom4([4]byte{10, 100, 0, 2}),
			PrefixLen: 24,
		},
	}, stack.AddressProperties{}); err != nil {
		t.Fatalf("add IPv4 address: %v", err)
	}
	client := tcpip.AddrFrom4([4]byte{10, 100, 0, 111})
	if err := s.AddStaticNeighbor(1, header.IPv4ProtocolNumber, client, tcpip.LinkAddress("\x02\x00\x00\x00\x00\x6f")); err != nil {
		t.Fatalf("add static neighbor: %v", err)
	}
	return s
}

func neighborCount(t *testing.T, s *stack.Stack) int {
	t.Helper()
	entries, err := s.Neighbors(1, header.IPv4ProtocolNumber)
	if err != nil {
		t.Fatalf("list neighbors: %v", err)
	}
	return len(entries)
}

// TestClearNeighborsAfterACK verifies that committing a DHCPv4 lease drops the
// shared stack's cached client MACs, while an offer does not. A client that
// reuses an address with a new interface MAC must be resolved by ARP again
// before the DNS VNF replies to it.
func TestClearNeighborsAfterACK(t *testing.T) {
	s := newNeighborStack(t)
	n := &sharedNetwork{stack: s}
	if got := neighborCount(t, s); got != 1 {
		t.Fatalf("neighbors before offer = %d, want 1", got)
	}

	offer := &dhcpv4.DHCPv4{}
	offer.UpdateOption(dhcpv4.OptMessageType(dhcpv4.MessageTypeOffer))
	n.clearNeighborsAfterACK(offer)
	if got := neighborCount(t, s); got != 1 {
		t.Fatalf("neighbors after offer = %d, want 1", got)
	}

	ack := &dhcpv4.DHCPv4{}
	ack.UpdateOption(dhcpv4.OptMessageType(dhcpv4.MessageTypeAck))
	n.clearNeighborsAfterACK(ack)
	if got := neighborCount(t, s); got != 0 {
		t.Fatalf("neighbors after ACK = %d, want 0", got)
	}

	var nilNetwork *sharedNetwork
	nilNetwork.clearNeighborsAfterACK(ack)
	n.clearNeighborsAfterACK(nil)
}

// TestClearNeighborsNoopAndError covers the nil guards and the warning path
// when the shared stack has no IPv4 NIC to clear.
func TestClearNeighborsNoopAndError(t *testing.T) {
	var nilNetwork *sharedNetwork
	nilNetwork.clearNeighbors()
	(&sharedNetwork{}).clearNeighbors()

	empty := stack.New(stack.Options{
		NetworkProtocols: []stack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
	})
	(&sharedNetwork{stack: empty}).clearNeighbors()
}

// TestClearSharedNeighbors verifies that a DHCPv4 reload can clear the shared
// DNS stack's cached client MACs, including when the network is unknown.
func TestClearSharedNeighbors(t *testing.T) {
	s := newNeighborStack(t)
	m := &VNFManager{shared: map[int64]*sharedNetwork{7: {stack: s}}}
	m.clearSharedNeighbors(7)
	if got := neighborCount(t, s); got != 0 {
		t.Fatalf("neighbors after reload = %d, want 0", got)
	}
	m.clearSharedNeighbors(0)
	m.clearSharedNeighbors(42)
}
