// Package tunnel implements symmetric TCP port forwarding over the UU Remote
// port mapping channel.
//
// A rule declares a listener on this device and a target reachable by the
// peer. Incoming CONNECT frames carry their own target address, so either side
// can initiate a mapping without the peer pre-registering that rule.
package tunnel

import (
	crand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/proto/gvpb"
	"github.com/wsyzxjn/uulink/pkg/settings"
)

// FrameSender sends a Message-wrapped PortMappingFrame to the remote peer.
type FrameSender interface {
	SendFrame(msg []byte) error
}

// Rule describes one local listener and the target reachable by the peer.
type Rule struct {
	ID         string
	LocalHost  string
	LocalPort  int
	TargetHost string
	TargetPort int
}

// SessionID is the port mapping session used by the captured protocol.
const SessionID = gvpb.DefaultMappingSession

const (
	maxFrameIDLength = 20
	maxTargetHostLen = 253
	remoteLogLimit   = time.Second
)

// SecurityPolicy defines inbound dial restrictions for CONNECT frames.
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

func isValidFrameID(id string) bool {
	if id == "" || len(id) > maxFrameIDLength {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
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

// RoutedFrameSender is an optional FrameSender extension. A sender that
// implements it receives the routing keys of every outgoing frame, so a
// multiplexing sender such as SessionPool does not have to decode the wire
// bytes a second time.
type RoutedFrameSender interface {
	FrameSender
	SendRoutedFrame(ruleID, streamID string, frameType gvpb.FrameType, msg []byte) error
}

// StreamReleaser is an optional FrameSender extension. The tunnel calls
// ReleaseStream once a stream is fully torn down and no further frame will be
// sent for it, so a multiplexing sender can drop its per-stream state.
type StreamReleaser interface {
	ReleaseStream(ruleID, streamID string)
}

// Stats holds a live snapshot of forwarded stream and byte counters.
type Stats struct {
	ActiveStreams int    `json:"active_streams"`
	TotalStreams  uint64 `json:"total_streams"`
	BytesSent     uint64 `json:"bytes_sent"`
	BytesReceived uint64 `json:"bytes_received"`
}

// Tunnel manages one or more local mapping rules and all PM streams.
type Tunnel struct {
	network        settings.Network
	sender         FrameSender
	rules          map[string]Rule
	listeners      map[string]net.Listener
	streams        sync.Map // stream key -> *stream
	nextIDs        map[string]uint32
	mu             sync.Mutex
	done           chan struct{}
	securityPolicy SecurityPolicy
	remoteLogTime  time.Time
	remoteLogged   bool
	maxInFlight    int
	earlyData      atomic.Bool

	activeStreams atomic.Int64
	totalStreams  atomic.Uint64
	bytesSent     atomic.Uint64
	bytesReceived atomic.Uint64
}

// stream is one forwarded TCP connection.
//
// Two goroutines serve a stream: readLoop moves bytes from the local
// connection to the peer, and writeLoop drains inbox, which carries the DATA
// and FIN frames received from the peer plus the local EOF notification. The
// transport's receive goroutine only enqueues, so a slow local application or
// target never stalls the other streams sharing the transport. All FIN state
// transitions run on writeLoop, which keeps them ordered behind the data they
// follow.
//
// The inbox is not sized from the local max_in_flight: the window is never
// negotiated, so the peer's own setting decides how many DATA frames arrive
// before an ACK, and enqueueing must not wait for room.
type stream struct {
	ruleID string
	id     string
	tunnel *Tunnel
	ready  chan struct{}
	ackSem chan struct{}
	closed chan struct{}
	wake   chan struct{}

	closeOnce sync.Once
	readyOnce sync.Once

	inboxMu sync.Mutex
	inbox   []inboundItem

	mu             sync.Mutex
	conn           net.Conn
	localFinSent   bool
	remoteFinRecv  bool
	halfCloseTimer *time.Timer
}

// inboundItem is one unit of work for a stream's writeLoop.
type inboundItem struct {
	payload  []byte
	fin      bool
	localEOF bool
}

// NewTunnel creates a tunnel for one rule.
func NewTunnel(rule Rule, sender FrameSender) *Tunnel {
	return NewTunnelWithRules([]Rule{rule}, sender)
}

// NewTunnelWithRules creates a tunnel for multiple local listeners. Rule IDs
// must be unique within one process.
func NewTunnelWithRules(rules []Rule, sender FrameSender) *Tunnel {
	t, _ := NewTunnelWithSettings(rules, sender, settings.Network{})
	return t
}

// NewTunnelWithSettings validates tuning before creating listeners or streams.
func NewTunnelWithSettings(rules []Rule, sender FrameSender, network settings.Network) (*Tunnel, error) {
	network, err := network.Resolve()
	if err != nil {
		return nil, err
	}
	t := &Tunnel{
		network:   network,
		sender:    sender,
		rules:     make(map[string]Rule, len(rules)),
		listeners: make(map[string]net.Listener, len(rules)),
		nextIDs:   make(map[string]uint32, len(rules)),
		done:      make(chan struct{}),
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
		t.rules[rule.ID] = rule
	}
	return t, nil
}

// Start begins listening for every configured rule.
func (t *Tunnel) Start() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.rules) == 0 {
		return fmt.Errorf("no port mapping rules configured")
	}

	ids := make([]string, 0, len(t.rules))
	for id := range t.rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	opened := make(map[string]net.Listener, len(ids))
	for _, id := range ids {
		rule := t.rules[id]
		addr := net.JoinHostPort(rule.LocalHost, strconv.Itoa(rule.LocalPort))
		ln, err := net.Listen("tcp", addr)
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
		go t.acceptLoop(rule, ln)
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

var readBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 32768)
		return &b
	},
}

func (t *Tunnel) configureTCPConn(conn net.Conn) {
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(time.Duration(t.network.KeepAliveSeconds) * time.Second)
		_ = tcpConn.SetNoDelay(true)
	}
}

// SetMaxInFlight configures the maximum unacknowledged DATA frames allowed in flight
// per stream before pausing reads from the local connection. Pass 0 for default (128).
// Pass a negative value to disable flow control.
func (t *Tunnel) SetMaxInFlight(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maxInFlight = n
}

// MaxInFlight returns the configured maximum in-flight DATA frames per stream.
func (t *Tunnel) MaxInFlight() int {
	return t.effectiveMaxInFlight()
}

// Stats returns a lock-free snapshot of active/total streams and bytes transferred.
func (t *Tunnel) Stats() Stats {
	active := int(t.activeStreams.Load())
	if active < 0 {
		active = 0
	}
	return Stats{
		ActiveStreams: active,
		TotalStreams:  t.totalStreams.Load(),
		BytesSent:     t.bytesSent.Load(),
		BytesReceived: t.bytesReceived.Load(),
	}
}

func (t *Tunnel) effectiveMaxInFlight() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.maxInFlight < 0 {
		return 0
	}
	if t.maxInFlight == 0 {
		return t.network.MaxInFlight
	}
	return t.maxInFlight
}

// newStream creates a stream and starts its writer. conn may be nil while the
// target is still being dialed; attachConn supplies it later.
func (t *Tunnel) newStream(ruleID, streamID string, conn net.Conn) *stream {
	s := &stream{
		ruleID: ruleID,
		id:     streamID,
		conn:   conn,
		tunnel: t,
		ready:  make(chan struct{}),
		closed: make(chan struct{}),
		wake:   make(chan struct{}, 1),
	}
	if limit := t.effectiveMaxInFlight(); limit > 0 {
		s.ackSem = make(chan struct{}, limit)
	}
	go s.writeLoop()
	return s
}

// SetSecurityPolicy configures inbound connection restrictions.
func (t *Tunnel) SetSecurityPolicy(policy SecurityPolicy) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.securityPolicy = policy
}

// EnableEarlyData lets each new local connection send its bytes right behind
// its CONNECT instead of a round trip later, after the peer's SYN_ACK. Enable
// it only for a peer known to queue such DATA until its target is connected;
// the official client relies on the SYN_ACK wait.
func (t *Tunnel) EnableEarlyData() {
	t.earlyData.Store(true)
}

// SecurityPolicy returns the active security policy.
func (t *Tunnel) SecurityPolicy() SecurityPolicy {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.securityPolicy
}

// Stop closes all listeners and active streams.
func (t *Tunnel) Stop() {
	t.mu.Lock()
	select {
	case <-t.done:
		t.mu.Unlock()
		return
	default:
		close(t.done)
	}
	listeners := make([]net.Listener, 0, len(t.listeners))
	for _, ln := range t.listeners {
		listeners = append(listeners, ln)
	}
	t.mu.Unlock()

	for _, ln := range listeners {
		ln.Close()
	}
	t.streams.Range(func(_, v any) bool {
		t.removeStream(v.(*stream), "")
		return true
	})
}

func (t *Tunnel) acceptLoop(rule Rule, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-t.done:
				return
			default:
				logging.Errorf("[tunnel] rule %s accept error: %v", rule.ID, err)
				continue
			}
		}

		t.configureTCPConn(conn)
		streamID := t.nextStreamID(rule.ID)
		s := t.newStream(rule.ID, streamID, conn)
		t.registerStream(streamKey(rule.ID, streamID), s)
		msg, err := newConnectMsg(rule.ID, streamID, rule.TargetHost, rule.TargetPort)
		if err != nil {
			logging.Errorf("[tunnel] build connect error: %v", err)
			t.removeStream(s, "")
			continue
		}
		if err := t.send(rule.ID, streamID, gvpb.TypeConnect, msg); err != nil {
			logging.Errorf("[tunnel] send connect error: %v", err)
			t.removeStream(s, "")
			continue
		}
		go s.readLoop(t.earlyData.Load())
	}
}

// HandleMessage processes a protobuf wire-format Message from the remote peer.
func (t *Tunnel) HandleMessage(data []byte) {
	if frame := decodeFrameForTunnel(data); frame != nil {
		t.HandleFrame(frame)
	}
}

// HandleFrame processes an already decoded port mapping frame. Callers that
// inspect the frame before dispatching it use this to avoid decoding twice.
//
// HandleFrame never waits for a stream: DATA and FIN are queued to the
// stream's writer, and CONNECT dials its target asynchronously.
func (t *Tunnel) HandleFrame(frame *gvpb.PortMappingFrame) {
	if frame == nil || !isValidFrameID(frame.RuleID) || !isValidFrameID(frame.StreamID) {
		return
	}

	key := streamKey(frame.RuleID, frame.StreamID)
	v, streamExists := t.streams.Load(key)

	switch frame.Type {
	case gvpb.TypeConnect:
		if streamExists {
			return
		}
		t.handleConnect(frame)

	case gvpb.TypeSynAck:
		if !streamExists {
			return
		}
		s := v.(*stream)
		var ack struct {
			OK      bool `json:"ok"`
			Version int  `json:"version"`
		}
		if err := json.Unmarshal(frame.Payload, &ack); err == nil && !ack.OK {
			t.removeStream(s, "")
			return
		}
		s.markReady()

	case gvpb.TypeData:
		if !streamExists {
			return
		}
		t.deliver(v.(*stream), inboundItem{payload: frame.Payload})

	case gvpb.TypeDataAck:
		if streamExists {
			v.(*stream).onACK()
		}

	case gvpb.TypeFin:
		if !streamExists {
			return
		}
		t.deliver(v.(*stream), inboundItem{fin: true})

	default:
		logging.Debugf("[tunnel] unknown frame type ignored")
	}
}

// deliver queues a peer frame. A peer that runs past every window it may be
// configured with does not wait for DATA_ACK, so its stream is closed instead
// of buffering without bound.
func (t *Tunnel) deliver(s *stream, item inboundItem) {
	if s.enqueue(item) {
		return
	}
	logging.Warnf("[tunnel] rule %s stream %s: peer exceeded %d unacknowledged frames; closing stream",
		s.ruleID, s.id, settings.MaxInFlightLimit)
	t.removeStream(s, gvpb.TypeFin)
}

func (t *Tunnel) handleConnect(frame *gvpb.PortMappingFrame) {
	var target struct {
		TargetHost string `json:"target_host"`
		TargetPort int    `json:"target_port"`
		Version    int    `json:"version"`
	}
	if err := json.Unmarshal(frame.Payload, &target); err != nil {
		if t.allowRemoteLog() {
			logging.Warnf("[tunnel] connect payload parse error: %v", err)
		}
		t.rejectConnect(frame.RuleID, frame.StreamID)
		return
	}
	if target.TargetHost == "" || target.TargetPort <= 0 {
		if t.allowRemoteLog() {
			logging.Warnf("[tunnel] connect payload missing target for rule %s", frame.RuleID)
		}
		t.rejectConnect(frame.RuleID, frame.StreamID)
		return
	}

	t.mu.Lock()
	policy := t.securityPolicy
	t.mu.Unlock()

	if err := policy.ValidateTarget(target.TargetHost, target.TargetPort); err != nil {
		if t.allowRemoteLog() {
			logging.Warnf("[tunnel] rule %s stream %s: connect target=%q port=%d rejected by security policy: %v",
				frame.RuleID, frame.StreamID, target.TargetHost, target.TargetPort, err)
		}
		t.rejectConnect(frame.RuleID, frame.StreamID)
		return
	}

	// Register the stream before dialing so a retransmitted CONNECT is
	// ignored and DATA sent early waits in its inbox, then dial off the
	// transport's receive goroutine: an unreachable target must not hold up
	// every other stream for the connect timeout.
	s := t.newStream(frame.RuleID, frame.StreamID, nil)
	t.registerStream(streamKey(frame.RuleID, frame.StreamID), s)
	go t.dialStream(s, target.TargetHost, target.TargetPort)
}

// rejectConnect answers a CONNECT that never became a stream. The sender may
// have bound the stream to a session when the CONNECT arrived, so release it.
func (t *Tunnel) rejectConnect(ruleID, streamID string) {
	msg, err := newSynAckMsg(ruleID, streamID, false)
	t.sendBuilt(ruleID, streamID, gvpb.TypeSynAck, msg, err)
	t.releaseBinding(ruleID, streamID)
}

func (t *Tunnel) dialStream(s *stream, host string, port int) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", addr, time.Duration(t.network.ConnectTimeoutSeconds)*time.Second)
	if err != nil {
		if t.allowRemoteLog() {
			logging.Warnf("[tunnel] connect target=%q error: %v", host, err)
		}
		t.removeStream(s, gvpb.TypeSynAck)
		return
	}
	if !s.attachConn(conn) {
		// The stream was torn down while the dial was in flight.
		conn.Close()
		return
	}
	t.configureTCPConn(conn)
	msg, err := newSynAckMsg(s.ruleID, s.id, true)
	t.sendBuilt(s.ruleID, s.id, gvpb.TypeSynAck, msg, err)
	s.markReady()
	logging.Debugf("[tunnel] stream connected: rule=%s stream=%s target=%q", s.ruleID, s.id, host)
	go s.readLoop(false)
}

func (t *Tunnel) allowRemoteLog() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.remoteLogTime.IsZero() || now.Sub(t.remoteLogTime) >= remoteLogLimit {
		t.remoteLogTime = now
		t.remoteLogged = false
	}
	if t.remoteLogged {
		return false
	}
	t.remoteLogged = true
	return true
}

func (t *Tunnel) nextStreamID(ruleID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextIDs[ruleID]++
	return strconv.FormatUint(uint64(t.nextIDs[ruleID]), 10)
}

// send routes one built frame to the peer.
func (t *Tunnel) send(ruleID, streamID string, frameType gvpb.FrameType, msg []byte) error {
	if routed, ok := t.sender.(RoutedFrameSender); ok {
		return routed.SendRoutedFrame(ruleID, streamID, frameType, msg)
	}
	return t.sender.SendFrame(msg)
}

func (t *Tunnel) sendBuilt(ruleID, streamID string, frameType gvpb.FrameType, msg []byte, err error) {
	if err != nil {
		logging.Errorf("[tunnel] build %s error: %v", frameType, err)
		return
	}
	if err := t.send(ruleID, streamID, frameType, msg); err != nil {
		logging.Warnf("[tunnel] send %s error (rule %s stream %s): %v", frameType, ruleID, streamID, err)
	}
}

func (t *Tunnel) sendFIN(ruleID, streamID string) {
	msg, err := newFINMsg(ruleID, streamID)
	t.sendBuilt(ruleID, streamID, gvpb.TypeFin, msg, err)
}

// releaseBinding tells a multiplexing sender that no frame will follow for
// the stream.
func (t *Tunnel) releaseBinding(ruleID, streamID string) {
	if releaser, ok := t.sender.(StreamReleaser); ok {
		releaser.ReleaseStream(ruleID, streamID)
	}
}

// removeStream tears a stream down exactly once: it leaves the stream table,
// its local connection is closed, the optional final frame (a FIN, or a
// negative SYN_ACK for a failed dial) is sent, and only then is the sender
// told that the stream is gone. Nothing is ever sent for a stream after its
// transport binding has been released.
func (t *Tunnel) registerStream(key string, s *stream) {
	t.streams.Store(key, s)
	t.activeStreams.Add(1)
	t.totalStreams.Add(1)
}

func (t *Tunnel) removeStream(s *stream, final gvpb.FrameType) {
	if !t.streams.CompareAndDelete(streamKey(s.ruleID, s.id), s) {
		return
	}
	t.activeStreams.Add(-1)
	s.close()
	switch final {
	case gvpb.TypeFin:
		t.sendFIN(s.ruleID, s.id)
	case gvpb.TypeSynAck:
		msg, err := newSynAckMsg(s.ruleID, s.id, false)
		t.sendBuilt(s.ruleID, s.id, gvpb.TypeSynAck, msg, err)
	}
	t.releaseBinding(s.ruleID, s.id)
}

func (t *Tunnel) closeStream(ruleID, streamID string) {
	if v, ok := t.streams.Load(streamKey(ruleID, streamID)); ok {
		t.removeStream(v.(*stream), "")
	}
}

// CloseStreams aborts only streams whose session has failed. Data from an old
// TCP stream must never be moved to a replacement transport without replay.
func (t *Tunnel) CloseStreams(refs []StreamRef) {
	for _, ref := range refs {
		t.closeStream(ref.RuleID, ref.StreamID)
	}
}

func (s *stream) onACK() {
	if s.ackSem != nil {
		select {
		case <-s.ackSem:
		default:
		}
	}
}

// attachConn installs the dialed target connection. It reports false when the
// stream was closed in the meantime.
func (s *stream) attachConn(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closed:
		return false
	default:
	}
	s.conn = conn
	return true
}

func (s *stream) connection() net.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn
}

// close releases the local resources of a stream. Frames are still sent by
// the caller (removeStream) after this returns, so it must not touch the
// sender.
func (s *stream) close() {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.markReady()
		s.mu.Lock()
		s.localFinSent = true
		s.remoteFinRecv = true
		if s.halfCloseTimer != nil {
			s.halfCloseTimer.Stop()
		}
		conn := s.conn
		s.mu.Unlock()
		if conn != nil {
			_ = conn.Close()
		}
	})
}

// enqueue hands a DATA frame, a remote FIN, or the local EOF to writeLoop
// without blocking. It refuses a peer frame only when the peer already has a
// full maximum window plus its FIN queued.
func (s *stream) enqueue(item inboundItem) bool {
	s.inboxMu.Lock()
	if !item.localEOF && len(s.inbox) > settings.MaxInFlightLimit {
		s.inboxMu.Unlock()
		return false
	}
	s.inbox = append(s.inbox, item)
	s.inboxMu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return true
}

// next waits for the oldest queued item. It reports false once the stream or
// the tunnel has shut down.
func (s *stream) next() (inboundItem, bool) {
	for {
		select {
		case <-s.closed:
			return inboundItem{}, false
		case <-s.tunnel.done:
			return inboundItem{}, false
		default:
		}
		s.inboxMu.Lock()
		if len(s.inbox) > 0 {
			item := s.inbox[0]
			s.inbox[0] = inboundItem{}
			s.inbox = s.inbox[1:]
			s.inboxMu.Unlock()
			return item, true
		}
		s.inboxMu.Unlock()
		select {
		case <-s.wake:
		case <-s.closed:
			return inboundItem{}, false
		case <-s.tunnel.done:
			return inboundItem{}, false
		}
	}
}

func (s *stream) armHalfCloseTimeout() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.halfCloseTimer != nil {
		s.halfCloseTimer.Stop()
	}
	s.halfCloseTimer = time.AfterFunc(time.Duration(s.tunnel.network.HalfCloseTimeoutSeconds)*time.Second, func() {
		s.mu.Lock()
		final := gvpb.FrameType("")
		if !s.localFinSent {
			// The peer finished but the local side never did: tell the peer
			// the stream is over so it does not wait for its own timeout.
			s.localFinSent = true
			final = gvpb.TypeFin
		}
		s.mu.Unlock()
		s.tunnel.removeStream(s, final)
	})
}

// handleLocalEOF runs on writeLoop once the local connection stopped
// delivering data.
func (s *stream) handleLocalEOF() (done bool) {
	s.mu.Lock()
	if s.localFinSent {
		s.mu.Unlock()
		return false
	}
	s.localFinSent = true
	bothClosed := s.remoteFinRecv
	s.mu.Unlock()

	if bothClosed {
		s.tunnel.removeStream(s, gvpb.TypeFin)
		return true
	}
	s.tunnel.sendFIN(s.ruleID, s.id)
	s.armHalfCloseTimeout()
	return false
}

// handleRemoteFIN runs on writeLoop after every DATA frame that preceded the
// FIN has been written locally.
func (s *stream) handleRemoteFIN() (done bool) {
	s.mu.Lock()
	if s.remoteFinRecv {
		s.mu.Unlock()
		return false
	}
	s.remoteFinRecv = true
	bothClosed := s.localFinSent
	conn := s.conn
	s.mu.Unlock()

	logging.Debugf("[tunnel] stream remote fin: rule=%s stream=%s (bothClosed=%v)", s.ruleID, s.id, bothClosed)

	if bothClosed {
		s.tunnel.removeStream(s, "")
		return true
	}
	if tcpConn, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = tcpConn.CloseWrite()
	}
	s.armHalfCloseTimeout()
	return false
}

// writeLoop is the single writer of the local connection.
func (s *stream) writeLoop() {
	select {
	case <-s.ready:
	case <-s.closed:
		return
	}
	for {
		item, ok := s.next()
		if !ok {
			return
		}
		switch {
		case item.localEOF:
			if s.handleLocalEOF() {
				return
			}
		case item.fin:
			if s.handleRemoteFIN() {
				return
			}
		default:
			if !s.writeData(item.payload) {
				return
			}
		}
	}
}

// writeData writes one DATA frame locally and then acknowledges it, which is
// what keeps the peer's in-flight window honest. The peer counts the frame
// against its window until the ACK arrives, so a stream whose ACK cannot be
// sent is closed rather than left running one slot short.
func (s *stream) writeData(payload []byte) bool {
	conn := s.connection()
	if conn == nil {
		return false
	}
	if _, err := conn.Write(payload); err != nil {
		// The local application or target went away, like a read error in
		// readLoop; it ends this stream and is no fault of the tunnel.
		logging.Debugf("[tunnel] local write ended stream: %v", err)
		s.tunnel.removeStream(s, gvpb.TypeFin)
		return false
	}
	s.tunnel.bytesReceived.Add(uint64(len(payload)))
	msg, err := newACKMsg(s.ruleID, s.id)
	if err == nil {
		err = s.tunnel.send(s.ruleID, s.id, gvpb.TypeDataAck, msg)
	}
	if err != nil {
		select {
		case <-s.closed:
		default:
			logging.Warnf("[tunnel] send DATA_ACK error (rule %s stream %s): %v; closing stream", s.ruleID, s.id, err)
		}
		s.tunnel.removeStream(s, gvpb.TypeFin)
		return false
	}
	return true
}

// readLoop moves bytes from the local connection to the peer. A local
// connection waits for the peer's SYN_ACK first unless early is set.
func (s *stream) readLoop(early bool) {
	if !early {
		select {
		case <-s.ready:
		case <-s.closed:
			return
		}
	}
	select {
	case <-s.closed:
		return
	default:
	}
	conn := s.connection()
	if conn == nil {
		return
	}

	pBuf := readBufPool.Get().(*[]byte)
	buf := *pBuf
	defer func() {
		readBufPool.Put(pBuf)
		s.enqueue(inboundItem{localEOF: true})
	}()

	for {
		n, err := conn.Read(buf)
		if n > 0 {
			if s.ackSem != nil {
				select {
				case s.ackSem <- struct{}{}:
				case <-s.closed:
					return
				case <-s.tunnel.done:
					return
				}
			}

			// Encode copies the payload, so the pooled buffer is reused as is.
			msg, msgErr := newDataMsg(s.ruleID, s.id, buf[:n])
			if msgErr != nil {
				logging.Errorf("[tunnel] build data error: %v", msgErr)
				return
			}
			if err := s.tunnel.send(s.ruleID, s.id, gvpb.TypeData, msg); err != nil {
				select {
				case <-s.closed:
				default:
					logging.Errorf("[tunnel] send data error: %v", err)
				}
				return
			}
			s.tunnel.bytesSent.Add(uint64(n))
		}
		if err != nil {
			if err != io.EOF {
				logging.Debugf("[tunnel] local stream ended: %v", err)
			}
			return
		}
	}
}

func (s *stream) markReady() {
	s.readyOnce.Do(func() {
		close(s.ready)
	})
}

// DecodeFrameForTunnel decodes a wire-format frame into a PortMappingFrame.
func DecodeFrameForTunnel(data []byte) *gvpb.PortMappingFrame {
	return decodeFrameForTunnel(data)
}

func decodeFrameForTunnel(data []byte) *gvpb.PortMappingFrame {
	if msg, err := decodeMsg(data); err == nil && msg.PortMappingFrame != nil {
		return msg.PortMappingFrame
	}

	var jmsg struct {
		Frame struct {
			SessionID string `json:"sessionId"`
			RuleID    string `json:"ruleId"`
			StreamID  string `json:"streamId"`
			Type      string `json:"type"`
			Payload   []byte `json:"payload"`
		} `json:"portMappingFrame"`
	}
	if err := json.Unmarshal(data, &jmsg); err != nil {
		logging.Debugf("[tunnel] message parse error: %v", err)
		return nil
	}
	if jmsg.Frame.RuleID == "" && jmsg.Frame.StreamID == "" {
		return nil
	}
	return &gvpb.PortMappingFrame{
		SessionID: jmsg.Frame.SessionID,
		RuleID:    jmsg.Frame.RuleID,
		StreamID:  jmsg.Frame.StreamID,
		Type:      gvpb.FrameType(jmsg.Frame.Type),
		Payload:   jmsg.Frame.Payload,
	}
}

func streamKey(ruleID, streamID string) string {
	return ruleID + "\x00" + streamID
}
