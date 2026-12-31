// Package tunnel forwards TCP connections over uulink WebRTC data channels.
package tunnel

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/datachannel"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

// Rule describes one local listener and the target reachable by the peer.
type Rule struct {
	ID          string
	Protocol    string
	SessionSlot int
	LocalHost   string
	LocalPort   int
	TargetHost  string
	TargetPort  int
}

const maxTargetHostLen = 253

const (
	drainBufSize    = 64 << 10
	maxDrainBufSize = 1 << 20
)

var drainBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, drainBufSize)
		return &buf
	},
}

var streamBufPool = sync.Pool{New: func() any { return new([32 << 10]byte) }}

// SecurityPolicy defines which TCP targets an incoming channel may reach.
//
// Loopback services are intentionally trusted. A local proxy listening on
// loopback can still reach non-loopback networks; use AllowedPorts to narrow
// the services exposed through a tunnel.
type SecurityPolicy struct {
	AllowLAN     bool
	AllowedPorts map[int]bool // nil allows all ports; an empty map allows none
}

// ValidateTarget checks whether target host and port are permitted.
func (p SecurityPolicy) ValidateTarget(host string, port int) error {
	if port <= 0 || port > 65535 {
		return fmt.Errorf("invalid port %d", port)
	}
	if !isValidTargetHost(host) {
		return fmt.Errorf("invalid target host")
	}
	if !p.AllowLAN && !isLoopbackHost(host) {
		return fmt.Errorf("non-loopback target host is blocked by default (enable -allow-lan to permit)")
	}
	if p.AllowedPorts != nil && !p.AllowedPorts[port] {
		return fmt.Errorf("target port %d is not in allowed ports whitelist", port)
	}
	return nil
}

// ParseAllowedPorts parses a comma-separated list of ports or port ranges.
// Examples: "8080", "22,80,443", "8000-8010,9000"
func ParseAllowedPorts(s string) (map[int]bool, error) {
	raw := s
	s = strings.TrimSpace(raw)
	if s == "" {
		if raw != "" {
			return nil, fmt.Errorf("port specification is empty")
		}
		return nil, nil
	}
	ports := make(map[int]bool)
	parts := strings.SplitSeq(s, ",")
	for part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty port entry")
		}
		if strings.Contains(part, "-") {
			rangeParts := strings.SplitN(part, "-", 2)
			startStr := strings.TrimSpace(rangeParts[0])
			endStr := strings.TrimSpace(rangeParts[1])
			start, err1 := strconv.Atoi(startStr)
			end, err2 := strconv.Atoi(endStr)
			if err1 != nil || err2 != nil || start <= 0 || end > 65535 || start > end {
				return nil, fmt.Errorf("invalid port range %q", part)
			}
			for p := start; p <= end; p++ {
				ports[p] = true
			}
		} else {
			p, err := strconv.Atoi(part)
			if err != nil || p <= 0 || p > 65535 {
				return nil, fmt.Errorf("invalid port %q", part)
			}
			ports[p] = true
		}
	}
	return ports, nil
}

// PortPair describes a matched local port and remote target port.
type PortPair struct {
	LocalPort  int
	RemotePort int
}

// ParsePortRange parses either a single port ("8080") or a range ("9000-9010").
func ParsePortRange(s string) (start, end int, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, fmt.Errorf("port is empty")
	}
	if strings.Contains(s, "-") {
		parts := strings.SplitN(s, "-", 2)
		startStr := strings.TrimSpace(parts[0])
		endStr := strings.TrimSpace(parts[1])
		start, err1 := strconv.Atoi(startStr)
		end, err2 := strconv.Atoi(endStr)
		if err1 != nil || err2 != nil || start <= 0 || end > 65535 || start > end {
			return 0, 0, fmt.Errorf("invalid port range %q", s)
		}
		return start, end, nil
	}
	p, err := strconv.Atoi(s)
	if err != nil || p <= 0 || p > 65535 {
		return 0, 0, fmt.Errorf("invalid port %q", s)
	}
	return p, p, nil
}

// ExpandPortRange takes local and remote port specifications (single ports or ranges)
// and expands them into matching 1-to-1 port pairs.
// Examples:
//
//	"8080", "8080" -> [{8080, 8080}]
//	"9000-9005", "8000-8005" -> [{9000, 8000}, {9001, 8001}, ...]
func ExpandPortRange(localSpec, remoteSpec string) ([]PortPair, error) {
	localStart, localEnd, err := ParsePortRange(localSpec)
	if err != nil {
		return nil, fmt.Errorf("local port: %w", err)
	}
	remoteStart, remoteEnd, err := ParsePortRange(remoteSpec)
	if err != nil {
		return nil, fmt.Errorf("remote port: %w", err)
	}

	localCount := localEnd - localStart + 1
	remoteCount := remoteEnd - remoteStart + 1
	if localCount != remoteCount {
		return nil, fmt.Errorf("local range has %d ports (%s) but remote range has %d ports (%s); ranges must be equal in length",
			localCount, localSpec, remoteCount, remoteSpec)
	}

	pairs := make([]PortPair, localCount)
	for i := range localCount {
		pairs[i] = PortPair{
			LocalPort:  localStart + i,
			RemotePort: remoteStart + i,
		}
	}
	return pairs, nil
}

// ParsePortMappingSpec parses a "LOCAL_SPEC:REMOTE_SPEC" mapping string into port pairs.
// Examples:
//
//	"8080:8080"
//	"9000-9005:8000-8005"
func ParsePortMappingSpec(spec string) ([]PortPair, error) {
	spec = strings.TrimSpace(spec)
	parts := strings.Split(spec, ":")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid mapping spec %q, want LOCAL_PORT:REMOTE_PORT or LOCAL_RANGE:REMOTE_RANGE", spec)
	}
	return ExpandPortRange(parts[0], parts[1])
}

func isValidTargetHost(host string) bool {
	if host == "" || len(host) > maxTargetHostLen {
		return false
	}
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '-', c == ':', c == '[', c == ']':
		default:
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	h = strings.Trim(h, "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	if ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// GenerateRuleID generates an 8-byte numeric rule identifier string.
func GenerateRuleID() string {
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	v := binary.BigEndian.Uint64(b[:]) & ((1 << 63) - 1)
	if v == 0 {
		v = uint64(time.Now().UnixNano())
	}
	return strconv.FormatUint(v, 10)
}

// Stats holds a live snapshot of forwarded stream and byte counters.
type Stats struct {
	ActiveStreams int    `json:"active_streams"`
	TotalStreams  uint64 `json:"total_streams"`
	BytesSent     uint64 `json:"bytes_sent"`
	BytesReceived uint64 `json:"bytes_received"`
	UDPDropped    uint64 `json:"udp_ingress_dropped"`
	UDPMoves      uint64 `json:"udp_migrations"`
	BondPaths     int    `json:"bond_paths"`
	BondedStreams int64  `json:"bonded_streams"`
}

// Tunnel owns the listeners and the TCP connections carried by its peers.
type Tunnel struct {
	network        settings.Network
	pool           *SessionPool
	bond           TCPBond
	bonded         atomic.Int64
	official       *officialMapping
	rules          map[string]Rule
	listeners      map[string]mappingListener
	mu             sync.Mutex
	ctx            context.Context
	cancel         context.CancelFunc
	securityPolicy SecurityPolicy
	activeStreams  atomic.Int64
	totalStreams   atomic.Uint64
	bytesSent      atomic.Uint64
	bytesReceived  atomic.Uint64
	udpDropped     atomic.Uint64
	udpMoves       atomic.Uint64
	udpTargets     map[string]*udpFlow
}

type mappingListener interface {
	io.Closer
	Addr() net.Addr
}

// NewTunnelWithSettings validates tuning before creating listeners or streams.
func NewTunnelWithSettings(rules []Rule, pool *SessionPool, network settings.Network) (*Tunnel, error) {
	network, err := network.Resolve()
	if err != nil {
		return nil, err
	}
	if err := ValidateSessionSlots(rules, network.SessionLimit); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	t := &Tunnel{
		network:   network,
		pool:      pool,
		rules:     make(map[string]Rule, len(rules)),
		listeners: make(map[string]mappingListener, len(rules)),
		ctx:       ctx,
		cancel:    cancel,
	}
	for _, rule := range rules {
		if rule.ID == "" {
			continue
		}
		if _, exists := t.rules[rule.ID]; exists {
			logging.Debugf("[tunnel] duplicate rule ID %s ignored", rule.ID)
			continue
		}
		if rule.LocalHost == "" {
			rule.LocalHost = "127.0.0.1"
		}
		if rule.Protocol == "" {
			rule.Protocol = "tcp"
		}
		if rule.Protocol != "tcp" && rule.Protocol != "udp" {
			cancel()
			return nil, fmt.Errorf("unknown mapping protocol %q", rule.Protocol)
		}
		t.rules[rule.ID] = rule
	}
	if pool.target > 1 {
		go pool.observe(ctx)
	}
	return t, nil
}

// Start begins listening for every configured rule.
func (t *Tunnel) Start() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if len(t.rules) == 0 {
		return fmt.Errorf("no port mapping rules configured")
	}

	ids := make([]string, 0, len(t.rules))
	for id := range t.rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	opened := make(map[string]mappingListener, len(ids))
	for _, id := range ids {
		rule := t.rules[id]
		addr := net.JoinHostPort(rule.LocalHost, strconv.Itoa(rule.LocalPort))
		var ln mappingListener
		var err error
		if rule.Protocol == "udp" {
			var packetConn net.PacketConn
			packetConn, err = net.ListenPacket("udp", addr)
			if err == nil {
				ln = &udpListener{UDPConn: packetConn.(*net.UDPConn)}
			}
		} else {
			ln, err = net.Listen("tcp", addr)
		}
		if err != nil {
			for _, openedLn := range opened {
				openedLn.Close()
			}
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		opened[id] = ln
	}

	for id, ln := range opened {
		rule := t.rules[id]
		t.listeners[id] = ln
		logging.Infof("[tunnel] rule %s: listening on %s -> peer-target %s:%d",
			rule.ID, ln.Addr().String(), rule.TargetHost, rule.TargetPort)
		if datagrams, ok := ln.(*udpListener); ok {
			go t.serveUDP(rule, datagrams.UDPConn)
		} else {
			go t.acceptLoop(rule, ln.(net.Listener))
		}
	}
	return nil
}

// ListenerAddr returns the bound address for a started rule.
func (t *Tunnel) ListenerAddr(ruleID string) (net.Addr, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	ln, ok := t.listeners[ruleID]
	if !ok {
		return nil, fmt.Errorf("rule %s has no listener", ruleID)
	}
	return ln.Addr(), nil
}

// MinSessions keeps explicitly pinned listeners available during auto scaling.
func (t *Tunnel) MinSessions() int {
	minimum := 1
	for _, rule := range t.rules {
		minimum = max(minimum, rule.SessionSlot)
	}
	return minimum
}

func (t *Tunnel) configureTCPConn(conn net.Conn) {
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(time.Duration(t.network.KeepAliveSeconds) * time.Second)
		_ = tcpConn.SetNoDelay(true)
	}
}

// Stats returns a lock-free snapshot of active/total streams and bytes transferred.
func (t *Tunnel) Stats() Stats {
	active := int(t.activeStreams.Load())
	if active < 0 {
		active = 0
	}
	stats := Stats{
		ActiveStreams: active,
		TotalStreams:  t.totalStreams.Load(),
		BytesSent:     t.bytesSent.Load(),
		BytesReceived: t.bytesReceived.Load(),
		UDPDropped:    t.udpDropped.Load(),
		UDPMoves:      t.udpMoves.Load(),
		BondedStreams: t.bonded.Load(),
	}
	if t.bond != nil {
		stats.BondPaths = t.bond.PathCount()
	}
	return stats
}

type TCPBond interface {
	TCPPeer
	PathCount() int
}

// UseBond installs the optional tunnel-wide QUIC connection before startup.
// Its logical TCP streams live until the tunnel closes, not an individual slot.
func (t *Tunnel) UseBond(b TCPBond) {
	t.bond = b
	b.OnTCP(func(ch datachannel.ReadWriteCloserDeadliner) {
		t.bonded.Add(1)
		defer t.bonded.Add(-1)
		t.acceptChannel(t.ctx, ch)
	})
}

func (t *Tunnel) SetSecurityPolicy(policy SecurityPolicy) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.securityPolicy = policy
}

func (t *Tunnel) AddSession(id string, peer TCPPeer) {
	ctx, cancel := context.WithCancel(t.ctx)
	s := &session{id: id, peer: peer, ctx: ctx, cancel: cancel}
	s.udpCtx, s.moveUDP = context.WithCancel(ctx)
	peer.OnTCP(func(ch datachannel.ReadWriteCloserDeadliner) {
		s.active.Add(1)
		defer s.active.Add(-1)
		t.acceptChannel(ctx, ch)
	})
	if datagrams, ok := peer.(datagramPeer); ok {
		datagrams.OnUDP(func(target string, ch datachannel.ReadWriteCloserDeadliner) {
			s.active.Add(1)
			defer s.active.Add(-1)
			t.acceptUDP(s, target, ch)
		})
	}
	t.pool.add(s)
}

func (t *Tunnel) Stop() {
	t.cancel()
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, ln := range t.listeners {
		_ = ln.Close()
	}
}

func (t *Tunnel) acceptLoop(rule Rule, listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		s := t.pool.acquireSlot(rule.SessionSlot)
		if s == nil {
			_ = conn.Close()
			continue
		}
		go t.forward(s, conn, rule)
	}
}

// Retry only the channel open. After the target has been written the peer may
// already have dialled it, even if the local write reports an error.
func (t *Tunnel) openTCP(s *session, pinned bool) (*session, datachannel.ReadWriteCloserDeadliner, error) {
	timeout := time.Duration(t.network.TransportTimeoutSeconds) * time.Second
	retry := !pinned && t.pool.SessionCount() > 1
	end := time.Now().Add(timeout)
	if retry {
		timeout = min(timeout/2, 2*time.Second)
	}
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	ch, err := s.peer.OpenTCP(ctx)
	cancel()
	if err != nil && retry && t.ctx.Err() == nil {
		if other := t.pool.acquire(0, s, false); other != nil {
			logging.Debugf("[pool] open on %s failed (%v), retrying on %s", s.id, err, other.id)
			s.active.Add(-1)
			s = other
			ctx, cancel = context.WithDeadline(s.ctx, end)
			ch, err = s.peer.OpenTCP(ctx)
			cancel()
		}
	}
	return s, ch, err
}

func (t *Tunnel) forward(s *session, conn net.Conn, rule Rule) {
	if t.official != nil {
		defer s.active.Add(-1)
		t.official.forward(s.ctx, conn, rule)
		return
	}
	if rule.SessionSlot == 0 && t.bond != nil && t.bond.PathCount() > 0 {
		ctx, cancel := context.WithTimeout(t.ctx, time.Duration(t.network.TransportTimeoutSeconds)*time.Second)
		ch, err := t.bond.OpenTCP(ctx)
		cancel()
		if err == nil {
			s.active.Add(-1)
			t.bonded.Add(1)
			defer t.bonded.Add(-1)
			t.forwardChannel(t.ctx, ch, conn, rule)
			return
		}
		logging.Warnf("[pool] opening bonded stream failed, using a single path: %v", err)
	}
	s, ch, err := t.openTCP(s, rule.SessionSlot != 0)
	defer s.active.Add(-1)
	if err != nil {
		_ = conn.Close()
		logging.Warnf("[tunnel] open tcp channel on session %s: %v", s.id, err)
		return
	}
	t.forwardChannel(s.ctx, ch, conn, rule)
}

func (t *Tunnel) forwardChannel(ctx context.Context, ch datachannel.ReadWriteCloserDeadliner, conn net.Conn, rule Rule) {
	defer t.closeChannel(ctx, ch)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { interrupt(ch, conn) })
	defer stop()
	_ = ch.SetWriteDeadline(time.Now().Add(time.Duration(t.network.TransportTimeoutSeconds) * time.Second))
	target := net.JoinHostPort(rule.TargetHost, strconv.Itoa(rule.TargetPort))
	if _, err := ch.WriteDataChannel([]byte(target), true); err != nil {
		return
	}
	t.bridge(ctx, conn, ch)
}

// The first text message names the target. Subsequent messages are binary,
// with an empty message for TCP EOF. Early binary messages may follow the
// target immediately on the same ordered stream before the target dial finishes.
func (t *Tunnel) acceptChannel(ctx context.Context, ch datachannel.ReadWriteCloserDeadliner) {
	defer t.closeChannel(ctx, ch)
	deadline := time.Now().Add(time.Duration(t.network.TransportTimeoutSeconds) * time.Second)
	_ = ch.SetReadDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { interrupt(ch, nil) })
	defer stop()
	var buf [maxTargetHostLen + 10]byte
	n, text, err := ch.ReadDataChannel(buf[:])
	if err != nil || !text {
		return
	}
	conn, err := t.dialTarget(ctx, "tcp", string(buf[:n]))
	if err != nil {
		logging.Debugf("[tunnel] dial target: %v", err)
		return
	}
	defer conn.Close()
	t.bridge(ctx, conn, ch)
}

func (t *Tunnel) dialTarget(ctx context.Context, network, target string) (net.Conn, error) {
	host, portString, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portString)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	policy := t.securityPolicy
	t.mu.Unlock()
	if err := policy.ValidateTarget(host, port); err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: time.Duration(t.network.ConnectTimeoutSeconds) * time.Second}
	return dialer.DialContext(ctx, network, net.JoinHostPort(host, strconv.Itoa(port)))
}

// closeChannel resets the outbound SCTP stream and drains inbound chunks until
// the peer's reset completes. Without draining, pion/sctp keeps unread chunks
// in the closing stream's reassembly queue and can pin the association's
// receiver window at zero, blocking new DataChannel handshakes on the peer.
func (t *Tunnel) closeChannel(ctx context.Context, ch datachannel.ReadWriteCloserDeadliner) {
	if ctx.Err() != nil {
		_ = ch.Close()
		return
	}
	timeout := time.Duration(t.network.TransportTimeoutSeconds) * time.Second
	_ = ch.SetReadDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { _ = ch.SetReadDeadline(time.Now()) })
	defer stop()
	_ = ch.Close()

	bufPtr := drainBufPool.Get().(*[]byte)
	defer drainBufPool.Put(bufPtr)
	buf := *bufPtr
	for {
		_, _, err := ch.ReadDataChannel(buf)
		if err == nil {
			continue
		}
		if errors.Is(err, io.ErrShortBuffer) && len(buf) < maxDrainBufSize {
			buf = make([]byte, len(buf)*2)
			continue
		}
		return
	}
}

type tcpChannel interface {
	io.Writer
	datachannel.Reader
	datachannel.ReadDeadliner
	datachannel.WriteDeadliner
}

func interrupt(ch tcpChannel, conn net.Conn) {
	now := time.Now()
	_ = ch.SetReadDeadline(now)
	_ = ch.SetWriteDeadline(now)
	if conn != nil {
		_ = conn.Close()
	}
}

// bridge copies both directions until they end. Native channels keep the other
// direction open after an EOF. An official mapping FIN closes the whole stream:
// UU Remote drops later data and sends no FIN in reply.
func (t *Tunnel) bridge(ctx context.Context, conn net.Conn, ch tcpChannel) {
	t.configureTCPConn(conn)
	t.activeStreams.Add(1)
	t.totalStreams.Add(1)
	defer t.activeStreams.Add(-1)
	_ = ch.SetReadDeadline(time.Time{})
	_ = ch.SetWriteDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() { interrupt(ch, conn) })
	defer stop()

	_, fullClose := ch.(*officialStream)
	sendDone := make(chan error, 1)
	recvDone := make(chan error, 1)
	peerEOF := make(chan struct{}, 1)
	idleTimeout := time.Duration(t.network.HalfCloseTimeoutSeconds) * time.Second
	var idleTimer atomic.Pointer[time.Timer]
	progress := func() {
		if timer := idleTimer.Load(); timer != nil {
			timer.Reset(idleTimeout)
		}
	}
	go func() { sendDone <- t.sendTCP(ctx, conn, ch, progress) }()
	go func() { recvDone <- t.receiveTCP(conn, ch, peerEOF, progress) }()

	var idle <-chan time.Time
	halfClose := func() {
		if idleTimer.Load() != nil {
			_ = ch.SetReadDeadline(time.Now())
			return
		}
		timer := time.NewTimer(idleTimeout)
		idleTimer.Store(timer)
		idle = timer.C
	}

	for sendDone != nil || recvDone != nil {
		select {
		case err := <-sendDone:
			sendDone = nil
			if err != nil || fullClose {
				interrupt(ch, conn)
				continue
			}
			halfClose()
		case <-peerEOF:
			peerEOF = nil
			halfClose()
		case <-idle:
			idle = nil
			interrupt(ch, conn)
		case err := <-recvDone:
			recvDone = nil
			if err != nil {
				interrupt(ch, conn)
			}
		}
	}
	if timer := idleTimer.Load(); timer != nil {
		timer.Stop()
	}
}

func (t *Tunnel) sendTCP(ctx context.Context, conn net.Conn, ch tcpChannel, progress func()) error {
	buf := streamBufPool.Get().(*[32 << 10]byte)
	defer streamBufPool.Put(buf)
	var last time.Time
	var volume int
	for {
		chunk := buf[:]
		lim := t.pool.budget.limiter.Load()
		if lim != nil {
			chunk = chunk[:lim.Burst()]
		}
		n, err := conn.Read(chunk)
		if n > 0 {
			if lim != nil {
				if time.Since(last) >= burstWindow {
					volume = 0
				}
				last = time.Now()
				volume += n
				if volume > bulkBytes {
					if waitErr := lim.WaitN(ctx, n); waitErr != nil {
						return waitErr
					}
				}
			}
			written, writeErr := ch.Write(buf[:n])
			t.bytesSent.Add(uint64(written))
			if writeErr != nil {
				return writeErr
			}
			progress()
		}
		if err == io.EOF {
			_, err = ch.Write(nil)
			return err
		}
		if err != nil {
			return err
		}
	}
}

func (t *Tunnel) receiveTCP(conn net.Conn, ch tcpChannel, peerEOF chan<- struct{}, progress func()) error {
	official, mapping := ch.(*officialStream)
	buf := streamBufPool.Get().(*[32 << 10]byte)
	defer streamBufPool.Put(buf)
	closedWrite := false
	for {
		n, text, err := ch.ReadDataChannel(buf[:])
		if closedWrite && errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if text {
			return fmt.Errorf("unexpected text on open tcp channel")
		}
		if closedWrite {
			return fmt.Errorf("unexpected data after tcp eof")
		}
		if n == 0 {
			if mapping {
				return io.EOF
			}
			if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
				return err
			}
			closedWrite = true
			peerEOF <- struct{}{}
			continue
		}
		written, err := conn.Write(buf[:n])
		t.bytesReceived.Add(uint64(written))
		if err != nil {
			return err
		}
		if mapping && len(official.unread) == 0 {
			if err := official.send(gvpb.TypeDataAck, nil); err != nil {
				return err
			}
		}
		progress()
	}
}
