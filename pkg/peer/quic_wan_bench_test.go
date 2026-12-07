//go:build uulink_quic && integration

package peer

import (
	"bytes"
	"container/heap"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/transport/v4"
	"github.com/pion/transport/v4/stdnet"
	"github.com/pion/webrtc/v4"
	"github.com/wsyzxjn/uulink/pkg/logging"
	"github.com/wsyzxjn/uulink/pkg/settings"
	"github.com/wsyzxjn/uulink/pkg/tunnel"
)

type wanProfile struct {
	name        string
	oneWayDelay time.Duration
	lossRate    float64
	reorderRate float64
	reorderLead time.Duration
	rateMbps    float64
}

type queuedPacket struct {
	deliverAt time.Time
	seq       uint64
	data      []byte
	addr      net.Addr
}

type packetHeap []queuedPacket

func (h packetHeap) Len() int { return len(h) }
func (h packetHeap) Less(i, j int) bool {
	if !h[i].deliverAt.Equal(h[j].deliverAt) {
		return h[i].deliverAt.Before(h[j].deliverAt)
	}
	return h[i].seq < h[j].seq
}
func (h packetHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *packetHeap) Push(x any)   { *h = append(*h, x.(queuedPacket)) }
func (h *packetHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

type wanLink struct {
	mu           sync.Mutex
	delayActive  bool
	impairActive bool
	profile      wanProfile
	rng          *rand.Rand
	nextSendTime time.Time
	seq          uint64
	dropped      atomic.Uint64
	reordered    atomic.Uint64
	sent         atomic.Uint64
}

func newWANLink(profile wanProfile, seed uint64) *wanLink {
	return &wanLink{
		delayActive: profile.oneWayDelay > 0,
		profile:     profile,
		rng:         rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
	}
}

func (l *wanLink) setImpairActive(v bool) {
	l.mu.Lock()
	l.impairActive = v
	l.nextSendTime = time.Time{}
	l.mu.Unlock()
}

type wanNet struct {
	transport.Net
	bufferBytes int
	link        *wanLink
}

func (n *wanNet) ListenUDP(network string, locAddr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := n.Net.ListenUDP(network, locAddr)
	if err != nil {
		return nil, err
	}
	if n.bufferBytes > 0 {
		_ = conn.SetReadBuffer(n.bufferBytes)
		_ = conn.SetWriteBuffer(n.bufferBytes)
	}
	return newWANUDPConn(conn, n.link), nil
}

type wanUDPConn struct {
	transport.UDPConn
	link   *wanLink
	mu     sync.Mutex
	queue  packetHeap
	wake   chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newWANUDPConn(inner transport.UDPConn, link *wanLink) *wanUDPConn {
	c := &wanUDPConn{
		UDPConn: inner,
		link:    link,
		wake:    make(chan struct{}, 1),
		closed:  make(chan struct{}),
	}
	go c.flushLoop()
	return c
}

func (c *wanUDPConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.UDPConn.Close()
}

func (c *wanUDPConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	c.link.mu.Lock()
	delayActive := c.link.delayActive
	impairActive := c.link.impairActive
	prof := c.link.profile
	now := time.Now()
	if (!delayActive && !impairActive) || (prof.oneWayDelay == 0 && prof.lossRate == 0 && prof.reorderRate == 0 && prof.rateMbps == 0) {
		c.link.mu.Unlock()
		return c.UDPConn.WriteTo(p, addr)
	}
	if impairActive {
		c.link.sent.Add(1)
		if prof.lossRate > 0 && c.link.rng.Float64() < prof.lossRate {
			c.link.dropped.Add(1)
			c.link.mu.Unlock()
			return len(p), nil
		}
	}
	sendAt := now
	if impairActive && prof.rateMbps > 0 {
		wireBytes := float64(len(p) + 42)
		txDur := time.Duration(wireBytes * 8.0 / (prof.rateMbps * 1e6) * float64(time.Second))
		if c.link.nextSendTime.After(sendAt) {
			sendAt = c.link.nextSendTime
		}
		c.link.nextSendTime = sendAt.Add(txDur)
	}
	delay := prof.oneWayDelay
	if impairActive && prof.reorderRate > 0 && prof.reorderLead > 0 && c.link.rng.Float64() < prof.reorderRate {
		c.link.reordered.Add(1)
		if delay > prof.reorderLead {
			delay -= prof.reorderLead
		} else {
			delay = 0
		}
	}
	c.link.seq++
	seq := c.link.seq
	c.link.mu.Unlock()

	cp := make([]byte, len(p))
	copy(cp, p)
	deliverAt := sendAt.Add(delay)

	c.mu.Lock()
	heap.Push(&c.queue, queuedPacket{deliverAt: deliverAt, seq: seq, data: cp, addr: addr})
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (c *wanUDPConn) WriteToUDP(b []byte, addr *net.UDPAddr) (int, error) {
	return c.WriteTo(b, addr)
}

func (c *wanUDPConn) flushLoop() {
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		c.mu.Lock()
		for len(c.queue) > 0 && !c.queue[0].deliverAt.After(time.Now()) {
			pkt := heap.Pop(&c.queue).(queuedPacket)
			c.mu.Unlock()
			_, _ = c.UDPConn.WriteTo(pkt.data, pkt.addr)
			c.mu.Lock()
		}
		var wait time.Duration
		if len(c.queue) > 0 {
			wait = time.Until(c.queue[0].deliverAt)
			if wait < 0 {
				wait = 0
			}
		} else {
			wait = time.Hour
		}
		c.mu.Unlock()

		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)

		select {
		case <-c.closed:
			return
		case <-c.wake:
		case <-timer.C:
		}
	}
}

func newEmulatedWebRTCAPI(network settings.Network, link *wanLink) *webrtc.API {
	s := webrtc.SettingEngine{LoggerFactory: newPionLoggerFactory()}
	s.DetachDataChannels()
	s.EnableDataChannelBlockWrite(true)
	s.SetSCTPMaxReceiveBufferSize(uint32(network.SCTPReceiveBufferBytes))
	s.SetSCTPMinCwnd(uint32(network.SCTPMinCwndBytes))
	s.SetSCTPCwndCAStep(uint32(network.SCTPCwndCAStepBytes))
	s.SetSCTPRTOMax(time.Duration(network.SCTPRTOMaxMS) * time.Millisecond)
	if stdNet, err := stdnet.NewNet(); err == nil {
		s.SetNet(&wanNet{Net: stdNet, bufferBytes: network.UDPBufferBytes, link: link})
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(s))
}

func localWANPeerPair(t testing.TB, network settings.Network, linkA, linkZ *wanLink) (*Peer, *Peer) {
	t.Helper()
	makePeer := func(link *wanLink) *Peer {
		var qc *tls.Certificate
		cfg := webrtc.Configuration{}
		if useQUIC(network, false) {
			var err error
			qc, err = quicCertificate()
			if err != nil {
				t.Fatal(err)
			}
			cfg.Certificates = []webrtc.Certificate{webrtc.CertificateFromX509(qc.PrivateKey, qc.Leaf)}
		}
		pc, err := newEmulatedWebRTCAPI(network, link).NewPeerConnection(cfg)
		if err != nil {
			t.Fatal(err)
		}
		p := newPeer(nil, network)
		p.quicCert = qc
		p.attachPeerConnection(pc)
		pc.OnDataChannel(p.acceptDataChannel)
		t.Cleanup(func() { _ = p.Close() })
		return p
	}
	a, z := makePeer(linkA), makePeer(linkZ)
	control, err := a.pc.CreateDataChannel("control", nil)
	if err != nil {
		t.Fatal(err)
	}
	a.attachControl(control)

	negotiate := func(from, to *Peer, description webrtc.SessionDescription) {
		gathered := webrtc.GatheringCompletePromise(from.pc)
		if err := from.pc.SetLocalDescription(description); err != nil {
			t.Fatal(err)
		}
		select {
		case <-gathered:
		case <-time.After(10 * time.Second):
			t.Fatal("ICE gathering timeout")
		}
		local := *from.pc.LocalDescription()
		local.SDP = from.wireSDP(local.SDP, from.pc.RemoteDescription())
		if err := to.pc.SetRemoteDescription(local); err != nil {
			t.Fatal(err)
		}
	}

	offer, err := a.pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	negotiate(a, z, offer)
	answer, err := z.pc.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	negotiate(z, a, answer)

	for _, ready := range []<-chan struct{}{a.ControlReady(), z.ControlReady()} {
		select {
		case <-ready:
		case <-time.After(15 * time.Second):
			t.Fatal("control channel readiness timeout")
		}
	}
	return a, z
}

func runWANTrial(t *testing.T, enableQUIC bool, prof wanProfile, bulkSize int) {
	t.Helper()
	network := settings.Defaults()
	network.EnableQUIC = settings.BoolPtr(enableQUIC)
	network.UDPBufferBytes = 16 << 20
	network.SCTPReceiveBufferBytes = 16 << 20
	network.SCTPMinCwndBytes = 128 << 10
	network.SCTPCwndCAStepBytes = 32 << 10
	network, err := network.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	payload := make([]byte, bulkSize)
	for i := range payload {
		payload[i] = byte(i*31 + i/251)
	}
	expected := sha256.Sum256(payload)
	chunk4 := payload[:bulkSize/4]
	expected4 := sha256.Sum256(chunk4)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var req [1]byte
				if _, err := io.ReadFull(conn, req[:]); err != nil {
					return
				}
				switch req[0] {
				case 'B':
					_, _ = conn.Write(payload)
				case '4':
					_, _ = conn.Write(chunk4)
				case 'P':
					_, _ = conn.Write([]byte("OK"))
				}
			}()
		}
	}()

	linkA := newWANLink(prof, 42)
	linkZ := newWANLink(prof, 1337)
	a, z := localWANPeerPair(t, network, linkA, linkZ)

	rule := tunnel.Rule{ID: "1", TargetHost: "127.0.0.1", TargetPort: ln.Addr().(*net.TCPAddr).Port}
	tunA, err := tunnel.NewTunnelWithSettings([]tunnel.Rule{rule}, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	tunZ, err := tunnel.NewTunnelWithSettings(nil, tunnel.NewSessionPool(1, nil), network)
	if err != nil {
		t.Fatal(err)
	}
	defer tunA.Stop()
	defer tunZ.Stop()
	tunA.AddSession("primary", a)
	tunZ.AddSession("primary", z)
	if err := tunA.Start(); err != nil {
		t.Fatal(err)
	}
	addr, err := tunA.ListenerAddr("1")
	if err != nil {
		t.Fatal(err)
	}

	// Activate WAN impairment after handshake, then do a tiny warmup to seed RTT.
	linkA.setImpairActive(true)
	linkZ.setImpairActive(true)
	for range 2 {
		c, err := net.DialTimeout("tcp", addr.String(), 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = c.Write([]byte{'P'})
		var resp [2]byte
		_, err = io.ReadFull(c, resp[:])
		_ = c.Close()
		if err != nil {
			t.Fatalf("warmup probe: %v", err)
		}
	}

	// Measure 1-stream bulk download + concurrent 200ms probes
	stopProbes := make(chan struct{})
	var probeLatencies []time.Duration
	var probeFailures int
	var probeWG sync.WaitGroup
	probeWG.Add(1)
	go func() {
		defer probeWG.Done()
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopProbes:
				return
			case <-ticker.C:
				start := time.Now()
				c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
				if err != nil {
					probeFailures++
					continue
				}
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				_, err = c.Write([]byte{'P'})
				var resp [2]byte
				if err == nil {
					_, err = io.ReadFull(c, resp[:])
				}
				_ = c.Close()
				if err != nil || string(resp[:]) != "OK" {
					probeFailures++
				} else {
					probeLatencies = append(probeLatencies, time.Since(start))
				}
			}
		}
	}()

	start1 := time.Now()
	c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(90 * time.Second))
	if _, err := c.Write([]byte{'B'}); err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	digest := sha256.New()
	n, err := io.Copy(digest, c)
	_ = c.Close()
	dur1 := time.Since(start1)
	close(stopProbes)
	probeWG.Wait()
	if err != nil || n != int64(len(payload)) || !bytes.Equal(digest.Sum(nil), expected[:]) {
		t.Fatalf("1-stream failed: n=%d err=%v", n, err)
	}
	mbps1 := float64(n) * 8 / dur1.Seconds() / 1e6

	// Measure 4-stream concurrent download (4 x bulkSize/4)
	start4 := time.Now()
	var wg4 sync.WaitGroup
	errCh := make(chan error, 4)
	for range 4 {
		wg4.Add(1)
		go func() {
			defer wg4.Done()
			c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
			if err != nil {
				errCh <- err
				return
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(90 * time.Second))
			if _, err := c.Write([]byte{'4'}); err != nil {
				errCh <- err
				return
			}
			d := sha256.New()
			got, err := io.Copy(d, c)
			if err != nil || got != int64(len(chunk4)) || !bytes.Equal(d.Sum(nil), expected4[:]) {
				errCh <- fmt.Errorf("4-stream copy: got=%d err=%v", got, err)
			}
		}()
	}
	wg4.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	dur4 := time.Since(start4)
	mbps4 := float64(len(chunk4)*4) * 8 / dur4.Seconds() / 1e6

	var p50, p95, pmax time.Duration
	if len(probeLatencies) > 0 {
		slices.Sort(probeLatencies)
		p50 = probeLatencies[len(probeLatencies)/2]
		p95 = probeLatencies[(len(probeLatencies)*95)/100]
		pmax = probeLatencies[len(probeLatencies)-1]
	}

	zStats := z.ConnectionStats()
	protoName := "sctp"
	extra := ""
	if enableQUIC && zStats.QUIC != nil {
		protoName = "quic"
		extra = fmt.Sprintf("quic_lost=%d srtt=%.1fms", zStats.QUIC.PacketsLost, zStats.QUIC.SmoothedRTTMs)
	} else if zStats.SCTP != nil {
		extra = fmt.Sprintf("sctp_cwnd=%dKiB srtt=%.1fms", zStats.SCTP.CongestionWindowBytes>>10, zStats.SCTP.SmoothedRTTMs)
	}
	t.Logf("%-18s %-4s | 1-stream: %6.1f Mbps (%5.2fs) | 4-stream: %6.1f Mbps (%5.2fs) | probe(n=%2d fail=%d) p50=%4dms p95=%4dms max=%4dms | %s | sim_drop=%d/%d",
		prof.name, protoName, mbps1, dur1.Seconds(), mbps4, dur4.Seconds(),
		len(probeLatencies), probeFailures, p50.Milliseconds(), p95.Milliseconds(), pmax.Milliseconds(),
		extra, linkZ.dropped.Load(), linkZ.sent.Load())
}

func TestWANTransportMatrix(t *testing.T) {
	if os.Getenv("UULINK_WAN_MATRIX") != "1" {
		t.Skip("set UULINK_WAN_MATRIX=1 to run the full 160ms WAN transport matrix")
	}
	level := logging.CurrentLevel()
	logging.SetLevel(logging.LevelError)
	defer logging.SetLevel(level)

	profiles := []wanProfile{
		{name: "loopback", oneWayDelay: 0, rateMbps: 0},
		{name: "wan_160ms_clean", oneWayDelay: 80 * time.Millisecond, rateMbps: 150},
		{name: "wan_160ms_loss0.1", oneWayDelay: 80 * time.Millisecond, lossRate: 0.001, rateMbps: 150},
		{name: "wan_160ms_loss0.5", oneWayDelay: 80 * time.Millisecond, lossRate: 0.005, rateMbps: 150},
		{name: "wan_160ms_loss1.0", oneWayDelay: 80 * time.Millisecond, lossRate: 0.010, rateMbps: 150},
		{name: "wan_160ms_reord1", oneWayDelay: 80 * time.Millisecond, reorderRate: 0.01, reorderLead: 10 * time.Millisecond, rateMbps: 150},
	}

	const bulkSize = 8 << 20 // 8 MiB per run
	for _, prof := range profiles {
		t.Run(prof.name+"/sctp", func(t *testing.T) {
			runWANTrial(t, false, prof, bulkSize)
		})
		t.Run(prof.name+"/quic", func(t *testing.T) {
			runWANTrial(t, true, prof, bulkSize)
		})
	}
}

// TestQUICUnderLoss verifies that the BBR-enabled QUIC transport transfers
// verified payloads cleanly under realistic WAN RTT and random packet loss.
func TestQUICUnderLoss(t *testing.T) {
	level := logging.CurrentLevel()
	logging.SetLevel(logging.LevelError)
	defer logging.SetLevel(level)

	prof := wanProfile{
		name:        "wan_160ms_loss0.5",
		oneWayDelay: 80 * time.Millisecond,
		lossRate:    0.005,
		rateMbps:    150,
	}
	runWANTrial(t, true, prof, 2<<20)
}
