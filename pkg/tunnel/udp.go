package tunnel

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/datachannel"
	"github.com/pion/transport/v4/packetio"
	"github.com/wsyzxjn/uulink/pkg/logging"
)

type udpListener struct{ *net.UDPConn }

func (listener *udpListener) Addr() net.Addr { return listener.LocalAddr() }

type udpSource struct {
	*packetio.Buffer
	address netip.AddrPort
	socket  *net.UDPConn
}

func (source *udpSource) Write(packet []byte) (int, error) {
	return source.socket.WriteToUDPAddrPort(packet, source.address)
}

func (t *Tunnel) serveUDP(rule Rule, socket *net.UDPConn) {
	sources := make(map[netip.AddrPort]*udpSource)
	var mutex sync.Mutex
	var packet [65535]byte
	for {
		size, address, err := socket.ReadFromUDPAddrPort(packet[:])
		if err != nil {
			return
		}
		mutex.Lock()
		source := sources[address]
		if source == nil && len(sources) < 256 {
			s := t.pool.acquireSlot(rule.SessionSlot)
			if s != nil {
				source = &udpSource{Buffer: packetio.NewBuffer(), address: address, socket: socket}
				source.SetLimitSize(1 << 20)
				source.SetLimitCount(512)
				sources[address] = source
				go func() {
					t.forwardUDP(s, source, net.JoinHostPort(rule.TargetHost, strconv.Itoa(rule.TargetPort)), rule.SessionSlot != 0)
					mutex.Lock()
					delete(sources, address)
					mutex.Unlock()
					_ = source.Close()
				}()
			}
		}
		if source != nil {
			if _, err := source.Buffer.Write(packet[:size]); err != nil {
				t.udpDropped.Add(1)
			}
		} else {
			t.udpDropped.Add(1)
		}
		mutex.Unlock()
	}
}

const roamingPrefix = "uulink-udp/1/"

func canRoam(s *session) bool {
	p, ok := s.peer.(interface{ SupportsUDPRoaming() bool })
	return ok && p.SupportsUDPRoaming()
}

// A UDP source owns its local socket for its entire idle lifetime. A new
// path opens a fresh unreliable channel but keeps the same target socket.
func (t *Tunnel) forwardUDP(s *session, source *udpSource, target string, pinned bool) {
	var id string
	if !pinned && t.pool.target > 1 && canRoam(s) {
		id = uuid.NewString()
	}
	var flow *udpFlow
	for generation := uint64(1); ; generation++ {
		pathCtx := s.ctx
		address := target
		if id != "" {
			t.pool.mu.Lock()
			pathCtx = s.udpCtx
			t.pool.mu.Unlock()
			address = roamingPrefix + id + "/" + strconv.FormatUint(generation, 10) + "/" + target
		}
		peer, ok := s.peer.(datagramPeer)
		if !ok {
			s.active.Add(-1)
			return
		}
		ctx, cancel := context.WithTimeout(pathCtx, time.Duration(t.network.TransportTimeoutSeconds)*time.Second)
		ch, err := peer.OpenUDP(ctx, address)
		cancel()
		if err != nil {
			s.active.Add(-1)
			logging.Debugf("[tunnel] open udp channel: %v", err)
			return
		}
		if flow == nil {
			flow = t.newUDPFlow(source, target)
			defer flow.stop()
		} else {
			t.udpMoves.Add(1)
			logging.Infof("[pool] moved UDP association to %s", s.id)
		}
		flow.attach(pathCtx, generation, ch)
		s.active.Add(-1)
		_ = ch.Close()
		if id == "" || flow.ctx.Err() != nil {
			return
		}
		// A channel close can precede the transport monitor's next poll.
		// A refused target on a healthy path must not be retried in a loop.
		select {
		case <-pathCtx.Done():
		case <-flow.ctx.Done():
			return
		case <-time.After(1500 * time.Millisecond):
			return
		}
		s = t.pool.acquire(0, s, true)
		if s == nil {
			return
		}
	}
}

func (t *Tunnel) acceptUDP(s *session, address string, ch datachannel.ReadWriteCloserDeadliner) {
	defer ch.Close()
	id, target, generation := "", address, uint64(1)
	if raw, mobile := strings.CutPrefix(address, roamingPrefix); mobile {
		if !canRoam(s) {
			return
		}
		key, rest, _ := strings.Cut(raw, "/")
		sequence, dest, _ := strings.Cut(rest, "/")
		gen, err := strconv.ParseUint(sequence, 10, 64)
		if err != nil || gen == 0 || uuid.Validate(key) != nil || dest == "" {
			return
		}
		id, target, generation = key, dest, gen
	}
	if id == "" {
		conn, err := t.dialTarget(s.ctx, "udp", target)
		if err != nil {
			logging.Debugf("[tunnel] dial UDP target: %v", err)
			return
		}
		flow := t.newUDPFlow(conn, target)
		defer flow.stop()
		flow.attach(s.ctx, generation, ch)
		return
	}
	flow := t.roamingTarget(s.ctx, id, target)
	if flow != nil && flow.target == target {
		flow.attach(s.ctx, generation, ch)
	}
}

func (t *Tunnel) roamingTarget(ctx context.Context, id, target string) *udpFlow {
	t.mu.Lock()
	existing := t.udpTargets[id]
	t.mu.Unlock()
	if existing != nil {
		return existing
	}
	conn, err := t.dialTarget(ctx, "udp", target)
	if err != nil {
		logging.Debugf("[tunnel] dial UDP target: %v", err)
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if other := t.udpTargets[id]; other != nil {
		_ = conn.Close()
		return other
	}
	if t.udpTargets == nil {
		t.udpTargets = make(map[string]*udpFlow)
	}
	flow := t.newUDPFlow(conn, target)
	t.udpTargets[id] = flow
	context.AfterFunc(flow.ctx, func() {
		t.mu.Lock()
		delete(t.udpTargets, id)
		t.mu.Unlock()
	})
	return flow
}

// Socket lifetime is independent of a particular DataChannel. The generation
// orders channel opens on paths with different delays. Packets in flight on a
// failed path remain unreliable and are never replayed.
type udpFlow struct {
	t          *Tunnel
	target     string
	socket     io.ReadWriteCloser
	ctx        context.Context
	stop       context.CancelFunc
	idle       time.Duration
	timer      *time.Timer
	mu         sync.Mutex
	generation uint64
	channel    datachannel.ReadWriteCloserDeadliner
}

func (t *Tunnel) newUDPFlow(socket io.ReadWriteCloser, target string) *udpFlow {
	ctx, cancel := context.WithCancel(t.ctx)
	f := &udpFlow{t: t, ctx: ctx, stop: cancel, target: target, socket: socket, idle: time.Duration(t.network.UDPIdleTimeoutSeconds) * time.Second}
	t.activeStreams.Add(1)
	t.totalStreams.Add(1)
	f.timer = time.AfterFunc(f.idle, cancel)
	context.AfterFunc(ctx, func() {
		f.timer.Stop()
		_ = socket.Close()
		t.activeStreams.Add(-1)
	})
	return f
}

func (f *udpFlow) attach(ctx context.Context, generation uint64, ch datachannel.ReadWriteCloserDeadliner) {
	f.mu.Lock()
	if f.ctx.Err() != nil || generation <= f.generation {
		f.mu.Unlock()
		return
	}
	old := f.channel
	first := f.generation == 0
	f.channel, f.generation = ch, generation
	f.mu.Unlock()
	if old != nil {
		interrupt(old, nil)
	}
	if first {
		go f.send()
	}
	unblock := func() { interrupt(ch, nil) }
	stopPath := context.AfterFunc(ctx, unblock)
	stopIdle := context.AfterFunc(f.ctx, unblock)
	defer stopPath()
	defer stopIdle()
	var packet [65535]byte
	for {
		size, text, err := ch.ReadDataChannel(packet[:])
		if err != nil || text {
			break
		}
		if _, err := f.socket.Write(packet[:size]); err != nil {
			f.stop()
			break
		}
		f.t.bytesReceived.Add(uint64(size))
		f.timer.Reset(f.idle)
	}
	f.mu.Lock()
	if f.generation == generation {
		f.channel = nil
	}
	f.mu.Unlock()
}

func (f *udpFlow) send() {
	defer f.stop()
	var packet [65535]byte
	for {
		size, err := f.socket.Read(packet[:])
		if err != nil {
			return
		}
		f.mu.Lock()
		ch := f.channel
		f.mu.Unlock()
		if ch == nil {
			f.t.udpDropped.Add(1)
			continue
		}
		if _, err := ch.Write(packet[:size]); err != nil {
			f.t.udpDropped.Add(1)
			interrupt(ch, nil)
			continue
		}
		f.t.bytesSent.Add(uint64(size))
		f.timer.Reset(f.idle)
	}
}
