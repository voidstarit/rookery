package host

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"github.com/rs/zerolog/log"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/voidstarit/rookery/internal/store"
)

const (
	dnsListenPort         = 53
	maxDNSCNAMEAnswerHops = 16
)

type sharedDNS struct {
	vnfID        int64
	handler      atomic.Pointer[dnsHandler]
	udpServer    *dns.Server
	tcpServer    *dns.Server
	udpConn      *gonet.UDPConn
	tcpListener  *gonet.TCPListener
	udpServer6   *dns.Server
	tcpServer6   *dns.Server
	udpConn6     *gonet.UDPConn
	tcpListener6 *gonet.TCPListener
	done         chan struct{}
	closeOnce    sync.Once
}

// current returns the handler currently serving DNS requests.
func (s *sharedDNS) current() *dnsHandler {
	return s.handler.Load()
}

// ServeDNS dispatches a request to the current handler, so a reload can swap
// the record/forwarder handler without replacing the listener.
func (s *sharedDNS) ServeDNS(writer dns.ResponseWriter, request *dns.Msg) {
	if handler := s.current(); handler != nil {
		handler.ServeDNS(writer, request)
	}
}

// addDNS starts a DNS server on the shared network stack. The endpoint is
// reachable at the network service address (.2) on UDP and TCP port 53.
func (n *sharedNetwork) addDNS(vnf store.VNF) error {
	handler, err := buildDNSHandler(vnf.Config)
	if err != nil {
		return err
	}
	handler.vnfID = vnf.ID
	handler.networkID = n.networkID
	for _, record := range vnf.Config.DNSRecords {
		log.Trace().
			Int64("vnf_id", vnf.ID).
			Int64("network_id", n.networkID).
			Str("name", record.Name).
			Str("type", record.Type).
			Str("value", record.Value).
			Uint32("ttl", record.TTL).
			Msg("DNS record loaded")
	}

	var wq waiter.Queue
	endpoint, tcpipErr := n.stack.NewEndpoint(udp.ProtocolNumber, header.IPv4ProtocolNumber, &wq)
	if tcpipErr != nil {
		return fmt.Errorf("create shared DNS UDP endpoint: %v", tcpipErr)
	}
	if err := endpoint.Bind(tcpip.FullAddress{NIC: 1, Port: dnsListenPort}); err != nil {
		endpoint.Close()
		return fmt.Errorf("bind shared DNS UDP endpoint: %v", err)
	}
	udpConn := gonet.NewUDPConn(&wq, endpoint)

	tcpListener, err := gonet.ListenTCP(n.stack, tcpip.FullAddress{NIC: 1, Port: dnsListenPort}, header.IPv4ProtocolNumber)
	if err != nil {
		_ = udpConn.Close()
		return fmt.Errorf("listen for shared DNS TCP: %v", err)
	}

	var udpConn6 *gonet.UDPConn
	var tcpListener6 *gonet.TCPListener
	if strings.TrimSpace(n.ipv6Address) != "" {
		ipv6IP, _, err := net.ParseCIDR(strings.TrimSpace(n.ipv6Address))
		if err != nil || ipv6IP.To4() != nil {
			_ = udpConn.Close()
			_ = tcpListener.Close()
			return fmt.Errorf("parse shared DNS IPv6 address %q: %w", n.ipv6Address, err)
		}
		listenAddr := tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFromSlice(ipv6IP.To16()), Port: dnsListenPort}
		var wq6 waiter.Queue
		endpoint6, tcpipErr := n.stack.NewEndpoint(udp.ProtocolNumber, header.IPv6ProtocolNumber, &wq6)
		if tcpipErr != nil {
			_ = udpConn.Close()
			_ = tcpListener.Close()
			return fmt.Errorf("create shared DNS IPv6 UDP endpoint: %v", tcpipErr)
		}
		if err := endpoint6.Bind(listenAddr); err != nil {
			endpoint6.Close()
			_ = udpConn.Close()
			_ = tcpListener.Close()
			return fmt.Errorf("bind shared DNS IPv6 UDP endpoint: %v", err)
		}
		udpConn6 = gonet.NewUDPConn(&wq6, endpoint6)
		tcpListener6, err = gonet.ListenTCP(n.stack, listenAddr, header.IPv6ProtocolNumber)
		if err != nil {
			_ = udpConn6.Close()
			_ = udpConn.Close()
			_ = tcpListener.Close()
			return fmt.Errorf("listen for shared DNS IPv6 TCP: %v", err)
		}
	}

	component := &sharedDNS{
		vnfID:        vnf.ID,
		udpConn:      udpConn,
		tcpListener:  tcpListener,
		udpConn6:     udpConn6,
		tcpListener6: tcpListener6,
		done:         make(chan struct{}),
	}
	component.handler.Store(handler)
	component.udpServer = &dns.Server{PacketConn: udpConn, Handler: component, UDPSize: 4096}
	component.tcpServer = &dns.Server{Listener: tcpListener, Handler: component}
	if udpConn6 != nil {
		component.udpServer6 = &dns.Server{PacketConn: udpConn6, Handler: component, UDPSize: 4096}
		component.tcpServer6 = &dns.Server{Listener: tcpListener6, Handler: component}
	}

	n.mu.Lock()
	if n.dns != nil {
		n.mu.Unlock()
		component.close()
		return errors.New("a DNS VNF is already registered on this network")
	}
	n.dns = component
	n.vnfs[vnf.ID] = vnf.Type
	n.mu.Unlock()

	go component.serve()
	log.Info().
		Int64("vnf_id", vnf.ID).
		Int64("network_id", n.networkID).
		Str("address", n.address).
		Str("ipv6_address", n.ipv6Address).
		Str("socket", n.socket).
		Int("records", len(vnf.Config.DNSRecords)).
		Bool("forward", vnf.Config.DNSForward).
		Strs("forwarders", handler.forwarders).
		Msg("DNS started on shared VNF memif")
	return nil
}

// serve starts every non-nil UDP and TCP DNS server for the shared listener,
// logging any failure other than a closed listener, and blocks until all of them
// have stopped before closing done.
func (s *sharedDNS) serve() {
	var wg sync.WaitGroup
	start := func(server *dns.Server, network string) {
		if server == nil {
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := server.ActivateAndServe(); err != nil && !errors.Is(err, net.ErrClosed) {
				log.Warn().Int64("vnf_id", s.vnfID).Str("network", network).Err(err).Msg("shared DNS server stopped")
			}
		}()
	}
	start(s.udpServer, "udp4")
	start(s.tcpServer, "tcp4")
	start(s.udpServer6, "udp6")
	start(s.tcpServer6, "tcp6")
	wg.Wait()
	close(s.done)
}

// close shuts down all DNS servers and closes their connections exactly once,
// waiting up to vnfStopTimeout for serve to finish. It is safe to call
// concurrently and ignores already-closed sockets.
func (s *sharedDNS) close() {
	s.closeOnce.Do(func() {
		if s.udpServer != nil || s.tcpServer != nil || s.udpServer6 != nil || s.tcpServer6 != nil {
			ctx, cancel := context.WithTimeout(context.Background(), vnfStopTimeout)
			defer cancel()
			for _, server := range []*dns.Server{s.udpServer, s.tcpServer, s.udpServer6, s.tcpServer6} {
				if server != nil {
					_ = server.ShutdownContext(ctx)
				}
			}
		}
		for _, conn := range []*gonet.UDPConn{s.udpConn, s.udpConn6} {
			if conn != nil {
				_ = conn.Close()
			}
		}
		for _, listener := range []*gonet.TCPListener{s.tcpListener, s.tcpListener6} {
			if listener != nil {
				_ = listener.Close()
			}
		}
		select {
		case <-s.done:
		case <-time.After(vnfStopTimeout):
		}
	})
}

type dnsWildcardRecords struct {
	suffix  string
	records []store.DNSRecord
}

type dnsDynamicRecord struct {
	source string
	record store.DNSRecord
}

// DNSRecordView is one dynamic record together with the DHCP VNF that owns it.
type DNSRecordView struct {
	Name        string
	Type        string
	Value       string
	TTL         uint32
	Source      string
	SourceVNFID int64
}

type dnsHandler struct {
	mu         sync.RWMutex
	vnfID      int64
	networkID  int64
	records    map[string][]store.DNSRecord
	dynamic    map[string][]dnsDynamicRecord
	wildcards  []dnsWildcardRecords
	forward    bool
	forwarders []string
}

// newDNSHandler builds a handler from the VNF record configuration, grouping
// records by canonical name and keeping wildcard records separate, longest suffix
// first. When forwarding is enabled without explicit forwarders it adopts the
// nameservers from /etc/resolv.conf and silently leaves the list empty on error.
func newDNSHandler(config store.VNFConfig) *dnsHandler {
	handler := &dnsHandler{
		records: make(map[string][]store.DNSRecord, len(config.DNSRecords)),
		dynamic: make(map[string][]dnsDynamicRecord),
		forward: config.DNSForward,
	}
	for _, record := range config.DNSRecords {
		name := dns.CanonicalName(strings.TrimSpace(record.Name))
		if strings.HasPrefix(name, "*.") {
			handler.wildcards = append(handler.wildcards, dnsWildcardRecords{
				suffix:  strings.TrimPrefix(name, "*."),
				records: append([]store.DNSRecord(nil), record),
			})
			continue
		}
		handler.records[name] = append(handler.records[name], record)
	}
	sort.Slice(handler.wildcards, func(i, j int) bool {
		return len(handler.wildcards[i].suffix) > len(handler.wildcards[j].suffix)
	})
	handler.forwarders = append([]string(nil), config.DNSForwarders...)
	if handler.forward && len(handler.forwarders) == 0 {
		if resolver, err := dns.ClientConfigFromFile("/etc/resolv.conf"); err == nil {
			port := resolver.Port
			if port == "" {
				port = "53"
			}
			for _, server := range resolver.Servers {
				handler.forwarders = append(handler.forwarders, net.JoinHostPort(server, port))
			}
		}
	}
	return handler
}

// buildDNSHandler validates a proposed runtime configuration and builds the
// handler that serves it.
func buildDNSHandler(config store.VNFConfig) (*dnsHandler, error) {
	if err := validateDNSConfig(config); err != nil {
		return nil, err
	}
	return newDNSHandler(config), nil
}

// validateDNSConfig checks the static records of a proposed DNS runtime
// configuration before a reload swaps them into a running listener.
func validateDNSConfig(config store.VNFConfig) error {
	for _, record := range config.DNSRecords {
		name := strings.TrimSpace(record.Name)
		if name == "" || name == "." {
			return errors.New("DNS record name is required")
		}
		if _, ok := dns.IsDomainName(name); !ok {
			return fmt.Errorf("invalid DNS record name %q", record.Name)
		}
		switch strings.ToUpper(strings.TrimSpace(record.Type)) {
		case "A":
			ip := net.ParseIP(strings.TrimSpace(record.Value))
			if ip == nil || ip.To4() == nil {
				return fmt.Errorf("DNS A record %q needs an IPv4 value", record.Name)
			}
		case "AAAA":
			ip := net.ParseIP(strings.TrimSpace(record.Value))
			if ip == nil || ip.To4() != nil {
				return fmt.Errorf("DNS AAAA record %q needs an IPv6 value", record.Name)
			}
		case "CNAME", "PTR":
			if _, ok := dns.IsDomainName(strings.TrimSpace(record.Value)); !ok {
				return fmt.Errorf("DNS %s record %q needs a domain value", record.Type, record.Name)
			}
		case "TXT":
		default:
			return fmt.Errorf("unsupported DNS record type %q", record.Type)
		}
	}
	return nil
}

// reloadDNS swaps the record and forwarder handler behind a running shared DNS
// listener. The listener, the handler identity, and lease-derived dynamic
// records survive; a failed validation leaves the previous handler serving.
func (n *sharedNetwork) reloadDNS(vnf store.VNF) error {
	n.mu.Lock()
	component := n.dns
	n.mu.Unlock()
	if component == nil {
		return errors.New("DNS VNF is not running")
	}
	if component.vnfID != vnf.ID {
		return fmt.Errorf("shared network %d serves DNS VNF %d, not %d", n.networkID, component.vnfID, vnf.ID)
	}
	next, err := buildDNSHandler(vnf.Config)
	if err != nil {
		return err
	}
	next.vnfID = vnf.ID
	next.networkID = n.networkID
	if current := component.current(); current != nil {
		current.mu.RLock()
		dynamic := make(map[string][]dnsDynamicRecord, len(current.dynamic))
		for name, records := range current.dynamic {
			dynamic[name] = append([]dnsDynamicRecord(nil), records...)
		}
		current.mu.RUnlock()
		next.dynamic = dynamic
	}
	component.handler.Store(next)
	return nil
}

// ServeDNS answers one DNS request: malformed or multi-question queries get
// FORMERR, non-INET classes and zone transfers are REFUSED, local and wildcard
// records are answered authoritatively, and unmatched names are NXDOMAIN unless
// forwarding is enabled, in which case failures become SERVFAIL.
func (h *dnsHandler) ServeDNS(writer dns.ResponseWriter, request *dns.Msg) {
	response := new(dns.Msg)
	response.SetReply(request)
	response.RecursionAvailable = h.forward
	if len(request.Question) != 1 {
		response.Rcode = dns.RcodeFormatError
		h.logResponse(writer, request, response, "format-error")
		_ = writer.WriteMsg(response)
		return
	}
	question := request.Question[0]
	log.Trace().
		Int64("vnf_id", h.vnfID).
		Int64("network_id", h.networkID).
		Str("client", writer.RemoteAddr().String()).
		Str("name", question.Name).
		Str("type", dnsTypeName(question.Qtype)).
		Str("class", dnsClassName(question.Qclass)).
		Msg("DNS query received")
	if question.Qclass != dns.ClassINET {
		response.Rcode = dns.RcodeRefused
		h.logResponse(writer, request, response, "refused-class")
		_ = writer.WriteMsg(response)
		return
	}
	switch question.Qtype {
	case dns.TypeAXFR, dns.TypeIXFR:
		response.Rcode = dns.RcodeRefused
		h.logResponse(writer, request, response, "refused-transfer")
		_ = writer.WriteMsg(response)
		return
	}
	if opt := request.IsEdns0(); opt != nil {
		response.SetEdns0(opt.UDPSize(), opt.Do())
	}

	name := dns.CanonicalName(question.Name)
	records, wildcard := h.lookup(name)
	if len(records) > 0 {
		response.Authoritative = true
		if !h.answer(request, response, question, name, records, wildcard) {
			h.logResponse(writer, request, response, "servfail")
			_ = writer.WriteMsg(response)
			return
		}
		h.logResponse(writer, request, response, "local")
		_ = writer.WriteMsg(response)
		return
	}
	if !h.forward {
		response.Rcode = dns.RcodeNameError
		h.logResponse(writer, request, response, "nxdomain")
		_ = writer.WriteMsg(response)
		return
	}
	forwarded, err := h.forwardQuery(request)
	if err != nil || forwarded == nil {
		response.Rcode = dns.RcodeServerFailure
		h.logResponse(writer, request, response, "servfail")
		_ = writer.WriteMsg(response)
		return
	}
	forwarded.Id = request.Id
	h.logResponse(writer, request, forwarded, "forward")
	_ = writer.WriteMsg(forwarded)
}

// logResponse emits a trace-level log line describing a response's source,
// rcode, answer count, and queried name when the request has one question.
func (h *dnsHandler) logResponse(writer dns.ResponseWriter, request, response *dns.Msg, source string) {
	event := log.Trace().
		Int64("vnf_id", h.vnfID).
		Int64("network_id", h.networkID).
		Str("client", writer.RemoteAddr().String()).
		Str("source", source).
		Str("rcode", dns.RcodeToString[response.Rcode]).
		Int("answers", len(response.Answer)).
		Bool("authoritative", response.Authoritative)
	if len(request.Question) == 1 {
		event = event.Str("name", request.Question[0].Name).Str("type", dnsTypeName(request.Question[0].Qtype))
	}
	event.Str("response", response.String()).Msg("DNS response")
}

// lookup returns the static and dynamic records for a canonical name, falling
// back to the first matching wildcard. The boolean reports whether the records
// came from a wildcard rather than an exact match.
func (h *dnsHandler) lookup(name string) ([]store.DNSRecord, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	records := h.records[name]
	dynamic := h.dynamic[name]
	if len(records) > 0 || len(dynamic) > 0 {
		combined := make([]store.DNSRecord, 0, len(records)+len(dynamic))
		combined = append(combined, records...)
		for _, record := range dynamic {
			combined = append(combined, record.record)
		}
		return combined, false
	}
	for _, wildcard := range h.wildcards {
		if name == wildcard.suffix || !strings.HasSuffix(name, "."+wildcard.suffix) {
			continue
		}
		return wildcard.records, true
	}
	return nil, false
}

// DynamicRecords returns a sorted snapshot of lease-derived records.
func (h *dnsHandler) DynamicRecords() []DNSRecordView {
	h.mu.RLock()
	defer h.mu.RUnlock()
	records := make([]DNSRecordView, 0)
	for _, entries := range h.dynamic {
		for _, entry := range entries {
			sourceID, _ := strconv.ParseInt(strings.TrimPrefix(entry.source, "dhcp-"), 10, 64)
			records = append(records, DNSRecordView{
				Name: entry.record.Name, Type: entry.record.Type, Value: entry.record.Value,
				TTL: entry.record.TTL, Source: entry.source, SourceVNFID: sourceID,
			})
		}
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Name == records[j].Name {
			if records[i].Type == records[j].Type {
				return records[i].Value < records[j].Value
			}
			return records[i].Type < records[j].Type
		}
		return records[i].Name < records[j].Name
	})
	return records
}

// StaticNameTaken reports whether name already has a configured local record.
// Dynamic DHCP records use it to avoid shadowing administrator-managed data.
func (h *dnsHandler) StaticNameTaken(name string) bool {
	name = dns.CanonicalName(strings.TrimSpace(name))
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.records[name]) > 0
}

// ReplaceDynamic replaces every dynamic record owned by source. The caller is
// responsible for avoiding collisions with other lease owners.
func (h *dnsHandler) ReplaceDynamic(source string, records []store.DNSRecord) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeDynamicLocked(source)
	for _, record := range records {
		name := dns.CanonicalName(strings.TrimSpace(record.Name))
		if name == "." || name == "" {
			continue
		}
		record.Name = name
		record.Type = strings.ToUpper(strings.TrimSpace(record.Type))
		h.dynamic[name] = append(h.dynamic[name], dnsDynamicRecord{source: source, record: record})
	}
}

// RemoveDynamic removes every dynamic record owned by source.
func (h *dnsHandler) RemoveDynamic(source string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeDynamicLocked(source)
}

// removeDynamicLocked drops every dynamic record owned by source, deleting map
// entries that become empty. The caller must hold h.mu for writing.
func (h *dnsHandler) removeDynamicLocked(source string) {
	for name, records := range h.dynamic {
		filtered := records[:0]
		for _, record := range records {
			if record.source != source {
				filtered = append(filtered, record)
			}
		}
		if len(filtered) == 0 {
			delete(h.dynamic, name)
			continue
		}
		h.dynamic[name] = filtered
	}
}

// answer appends the response records for owner. It follows a CNAME chain
// through local records when the query asks for another type, forwards the
// canonical target when forwarding is enabled, and stops at a terminal local
// name or an unforwarded out-of-zone target. It returns false after setting
// SERVFAIL for a CNAME loop or a failed target-forwarding attempt. Exact-name
// and ANY queries return every record whose type matches the question.
func (h *dnsHandler) answer(request, response *dns.Msg, question dns.Question, owner string, records []store.DNSRecord, wildcard bool) bool {
	if question.Qtype == dns.TypeCNAME || question.Qtype == dns.TypeANY {
		for _, record := range records {
			if question.Qtype == dns.TypeANY || recordQType(record.Type) == question.Qtype {
				response.Answer = append(response.Answer, dnsRecordRR(record, owner, wildcard))
			}
		}
		return true
	}

	currentOwner, currentWildcard := owner, wildcard
	currentRecords := records
	seen := map[string]struct{}{dns.CanonicalName(owner): {}}
	for hop := 0; hop < maxDNSCNAMEAnswerHops; hop++ {
		cname := findCNAME(currentRecords)
		if cname == nil {
			for _, record := range currentRecords {
				if recordQType(record.Type) == question.Qtype {
					response.Answer = append(response.Answer, dnsRecordRR(record, currentOwner, currentWildcard))
				}
			}
			return true
		}
		response.Answer = append(response.Answer, dnsRecordRR(*cname, currentOwner, currentWildcard))
		target := dns.CanonicalName(strings.TrimSpace(cname.Value))
		if _, loop := seen[target]; loop {
			response.Rcode = dns.RcodeServerFailure
			return false
		}
		seen[target] = struct{}{}
		targetRecords, targetWildcard := h.lookup(target)
		if len(targetRecords) > 0 {
			currentOwner, currentWildcard = target, targetWildcard
			currentRecords = targetRecords
			continue
		}
		if !h.forward {
			return true
		}
		forwarded, err := h.forwardTarget(request, target, question.Qtype)
		if err != nil || forwarded == nil {
			response.Rcode = dns.RcodeServerFailure
			return false
		}
		mergeForwardedResponse(response, forwarded)
		return true
	}
	response.Rcode = dns.RcodeServerFailure
	return false
}

// findCNAME returns the first CNAME record in records, or nil when none is
// present.
func findCNAME(records []store.DNSRecord) *store.DNSRecord {
	for index := range records {
		if records[index].Type == "CNAME" {
			return &records[index]
		}
	}
	return nil
}

// forwardTarget asks the configured forwarders to resolve a local CNAME's
// canonical target for qtype, preserving the client's CD flag and EDNS options.
func (h *dnsHandler) forwardTarget(request *dns.Msg, target string, qtype uint16) (*dns.Msg, error) {
	query := new(dns.Msg)
	query.SetQuestion(target, qtype)
	query.RecursionDesired = true
	query.CheckingDisabled = request.CheckingDisabled
	if opt := request.IsEdns0(); opt != nil {
		query.SetEdns0(opt.UDPSize(), opt.Do())
	}
	return h.forwardQuery(query)
}

// mergeForwardedResponse appends a forwarded target answer, authority records,
// and non-OPT additional records to response, adopting its non-success rcode.
func mergeForwardedResponse(response, forwarded *dns.Msg) {
	response.Answer = append(response.Answer, forwarded.Answer...)
	response.Ns = append(response.Ns, forwarded.Ns...)
	for _, rr := range forwarded.Extra {
		if rr.Header().Rrtype == dns.TypeOPT {
			continue
		}
		response.Extra = append(response.Extra, rr)
	}
	if forwarded.Rcode != dns.RcodeSuccess {
		response.Rcode = forwarded.Rcode
	}
}

// forwardQuery sends the request to the configured forwarders in order over UDP
// with a three-second timeout, retrying over TCP when a reply is truncated. It
// returns the first usable reply, or the last error when every forwarder fails.
func (h *dnsHandler) forwardQuery(request *dns.Msg) (*dns.Msg, error) {
	var lastErr error
	qname, qtype := "", uint16(0)
	if len(request.Question) > 0 {
		qname = request.Question[0].Name
		qtype = request.Question[0].Qtype
	}
	for _, forwarder := range h.forwarders {
		log.Trace().
			Int64("vnf_id", h.vnfID).
			Int64("network_id", h.networkID).
			Str("name", qname).
			Str("type", dnsTypeName(qtype)).
			Str("forwarder", forwarder).
			Msg("DNS forwarding query")
		client := &dns.Client{Net: "udp", Timeout: 3 * time.Second, UDPSize: 4096}
		response, rtt, err := client.Exchange(request, forwarder)
		if err != nil {
			lastErr = err
			log.Trace().
				Int64("vnf_id", h.vnfID).
				Int64("network_id", h.networkID).
				Str("forwarder", forwarder).
				Err(err).
				Msg("DNS forwarder failed")
			continue
		}
		if response == nil {
			lastErr = errors.New("empty DNS response")
			continue
		}
		if response.Truncated {
			tcpClient := &dns.Client{Net: "tcp", Timeout: 5 * time.Second}
			if tcpResponse, tcpRTT, tcpErr := tcpClient.Exchange(request, forwarder); tcpErr == nil && tcpResponse != nil {
				log.Trace().
					Int64("vnf_id", h.vnfID).
					Int64("network_id", h.networkID).
					Str("forwarder", forwarder).
					Dur("rtt", tcpRTT).
					Str("rcode", dns.RcodeToString[tcpResponse.Rcode]).
					Int("answers", len(tcpResponse.Answer)).
					Msg("DNS forwarded response (tcp fallback)")
				return tcpResponse, nil
			}
		}
		log.Trace().
			Int64("vnf_id", h.vnfID).
			Int64("network_id", h.networkID).
			Str("forwarder", forwarder).
			Dur("rtt", rtt).
			Str("rcode", dns.RcodeToString[response.Rcode]).
			Int("answers", len(response.Answer)).
			Msg("DNS forwarded response")
		return response, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no DNS forwarders configured")
	}
	return nil, lastErr
}

// dnsRecordRR converts a stored record into a DNS resource record using owner as
// the answer name, canonicalizing it for wildcard hits and falling back to the
// record's own name when owner is empty. Unknown record types are emitted as TXT.
func dnsRecordRR(record store.DNSRecord, owner string, wildcard bool) dns.RR {
	name := owner
	if wildcard {
		name = dns.CanonicalName(owner)
	} else if name == "" {
		name = record.Name
	}
	header := dns.RR_Header{Name: dns.Fqdn(name), Rrtype: recordQType(record.Type), Class: dns.ClassINET, Ttl: record.TTL}
	switch record.Type {
	case "A":
		return &dns.A{Hdr: header, A: net.ParseIP(record.Value).To4()}
	case "AAAA":
		return &dns.AAAA{Hdr: header, AAAA: net.ParseIP(record.Value)}
	case "CNAME":
		return &dns.CNAME{Hdr: header, Target: dns.Fqdn(record.Value)}
	case "TXT":
		return &dns.TXT{Hdr: header, Txt: []string{record.Value}}
	case "PTR":
		return &dns.PTR{Hdr: header, Ptr: dns.Fqdn(record.Value)}
	default:
		return &dns.TXT{Hdr: header, Txt: []string{record.Value}}
	}
}

// recordQType maps a stored record type to its DNS query type, defaulting to TXT
// for unknown types.
func recordQType(recordType string) uint16 {
	switch recordType {
	case "A":
		return dns.TypeA
	case "AAAA":
		return dns.TypeAAAA
	case "CNAME":
		return dns.TypeCNAME
	case "TXT":
		return dns.TypeTXT
	case "PTR":
		return dns.TypePTR
	default:
		return dns.TypeTXT
	}
}

// dnsTypeName returns the mnemonic for a DNS query type, or "TYPE<n>" when the
// type is not in the standard table.
func dnsTypeName(qtype uint16) string {
	if name, ok := dns.TypeToString[qtype]; ok {
		return name
	}
	return fmt.Sprintf("TYPE%d", qtype)
}

// dnsClassName returns the mnemonic for a DNS class, or "CLASS<n>" when the class
// is not in the standard table.
func dnsClassName(qclass uint16) string {
	if name, ok := dns.ClassToString[qclass]; ok {
		return name
	}
	return fmt.Sprintf("CLASS%d", qclass)
}
